package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/pipeline"
	"github.com/kadir/semantic-file-os/core/internal/server"
	"github.com/kadir/semantic-file-os/core/internal/storage"
	"github.com/kadir/semantic-file-os/core/internal/watcher"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:47831", "Yerel HTTP/SSE dinleme adresi")
	tokenFlag := flag.String("token", "", "Oturum guvenlik anahtari (bos birakilirsa otomatik uretilir)")
	dbPath := flag.String("db", defaultDBPath(), "SQLite veritabani yolu")
	modelsDir := flag.String("models", onnx.DefaultModelsDir(), "ONNX model ve runtime onbellek klasoru")
	noEmbed := flag.Bool("no-embed", false, "ONNX embedding motorunu devre disi birak")
	noOCR := flag.Bool("no-ocr", false, "ONNX PP-OCRv4 motorunu devre disi birak")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	token := *tokenFlag
	if token == "" {
		token = generateToken()
	}

	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		fatal(err)
	}
	defer db.Close()

	broker := server.NewEventBroker()

	// Stream live model download progress over SSE for clean first-run setup UI
	onnx.SetProgressCallback(func(item string, downloaded, total int64) {
		pct := 0.0
		if total > 0 {
			pct = float64(downloaded) * 100.0 / float64(total)
		}
		broker.Publish(pipeline.Event{
			Type: "model_download_progress",
			Payload: map[string]any{
				"item":             item,
				"downloaded_bytes": downloaded,
				"total_bytes":      total,
				"percent":          pct,
			},
		})
	})

	// Start HTTP + SSE + fsnotify watcher immediately so POST /api/v1/roots works right after SFOS_READY
	var (
		srv       *server.Server
		embedder  *onnx.Embedder
		ocrEngine parser.OCRProvider
	)

	w, werr := watcher.New(
		func(evCtx context.Context, ev watcher.FileEvent) {
			switch ev.Type {
			case watcher.EventRemove:
				if n, err := db.MarkFileMissing(evCtx, ev.Path); err == nil && n > 0 {
					broker.Publish(pipeline.Event{
						Type:    "file_missing",
						Payload: map[string]any{"path": ev.Path},
					})
				}
			case watcher.EventUpsert:
				if err := pipeline.IndexSingleFile(evCtx, db, ev.RootID, ev.Path, pipeline.IndexOptions{
					Embedder: embedder,
					OCR:      ocrEngine,
					OnEvent:  broker.Publish,
				}); err != nil {
					fmt.Fprintf(os.Stderr, "[WATCHER HATA] %s: %v\n", ev.Path, err)
				}
			}
		},
		func(pollCtx context.Context, root storage.WatchedRoot) {
			_, _ = pipeline.IndexDirectory(pollCtx, db, root.Path, pipeline.IndexOptions{
				Embedder: embedder,
				OCR:      ocrEngine,
				OnEvent:  broker.Publish,
			})
		},
		func(msg string) {
			fmt.Fprintln(os.Stderr, "[WATCHER]", msg)
		},
	)
	if werr != nil {
		fatal(fmt.Errorf("watcher init: %w", werr))
	}
	if roots, rerr := db.ListWatchedRoots(ctx); rerr == nil {
		for _, r := range roots {
			if r.Enabled {
				_ = w.AddRoot(ctx, r)
			}
		}
	}
	go func() {
		_ = w.Run(ctx)
	}()

	srv = server.New(db, nil, nil, w, broker, token)
	srv.SetEngines(nil, nil, w, *noEmbed, "Yapay zeka modelleri hazırlanıyor...")

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fatal(fmt.Errorf("listen %s: %w", *addr, err))
	}

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Machine-readable readiness line for Tauri v2 Sidecar stdout parsing
	fmt.Printf("SFOS_READY addr=http://%s token=%s\n", ln.Addr().String(), token)

	// Initialize ONNX Embedder + PP-OCRv4 asynchronously
	go func() {
		if !*noEmbed {
			emb, eerr := onnx.NewEmbedder(ctx, *modelsDir, func(msg string) {
				fmt.Fprintln(os.Stderr, "[AI]", msg)
			})
			if eerr != nil {
				fmt.Fprintf(os.Stderr, "[AI HATA] embedder init: %v\n", eerr)
				srv.SetEngines(nil, nil, w, false, "Embedding modeli yüklenemedi: "+eerr.Error())
			} else {
				embedder = emb
			}
		}

		if !*noOCR {
			ocr, oerr := onnx.NewOCREngine(ctx, *modelsDir, func(msg string) {
				fmt.Fprintln(os.Stderr, "[OCR]", msg)
			})
			if oerr != nil {
				fmt.Fprintf(os.Stderr, "[OCR UYARI] OCR baslatilamadi: %v\n", oerr)
			} else {
				ocrEngine = ocr
			}
		}

		srv.SetEngines(embedder, ocrEngine, w, true, "Hazır — arka plan izleyici aktif")
		broker.Publish(pipeline.Event{
			Type: "models_ready",
			Payload: map[string]any{
				"embedder_ready": embedder != nil,
				"ocr_ready":      ocrEngine != nil,
			},
		})
	}()

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutCtx)
	}()

	if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
		fatal(err)
	}
}

func defaultDBPath() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "SemanticFileOS", "index.db")
	}
	return filepath.Join(".", ".sfos", "index.db")
}

func generateToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "Hata: %v\n", err)
	os.Exit(1)
}
