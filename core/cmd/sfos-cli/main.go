package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/intelligence"
	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/pipeline"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	ctx := context.Background()
	cmd := strings.ToLower(os.Args[1])
	args := os.Args[2:]

	switch cmd {
	case "index":
		runIndex(ctx, args)
	case "search":
		runSearch(ctx, args)
	case "collections":
		runCollections(ctx, args)
	case "duplicates":
		runDuplicates(ctx, args)
	case "rename":
		runRename(ctx, args)
	case "stats":
		runStats(ctx, args)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Bilinmeyen komut: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func defaultDBPath() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "SemanticFileOS", "index.db")
	}
	return filepath.Join(".", ".sfos", "index.db")
}

func runIndex(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite veritabani dosya yolu")
	modelsDir := fs.String("models", onnx.DefaultModelsDir(), "ONNX model ve runtime onbellek klasoru")
	noEmbed := fs.Bool("no-embed", false, "Yalnizca FTS5 indeksleme (ONNX embedding olmadan)")
	enableOCR := fs.Bool("ocr", true, "Gorseller ve taranmis PDF sayfalari icin PP-OCRv4 OCR kullan")
	workers := fs.Int("workers", 0, "Es zamanli ayristirici sayisi (0 = otomatik)")
	verbose := fs.Bool("v", false, "Her dosya icin ayrintili cikti")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Kullanim: sfos-cli index [bayraklar] <klasor_yolu>")
		os.Exit(1)
	}
	targetDir := fs.Arg(0)

	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		fatal(err)
	}
	defer db.Close()

	var embedder *onnx.Embedder
	if !*noEmbed {
		embedder, err = onnx.NewEmbedder(ctx, *modelsDir, func(msg string) {
			fmt.Println("  [AI]", msg)
		})
		if err != nil {
			fatal(fmt.Errorf("ONNX embedder baslatilamadi: %w", err))
		}
		defer embedder.Close()
	}

	var ocrEngine parser.OCRProvider
	if *enableOCR {
		ocr, oerr := onnx.NewOCREngine(ctx, *modelsDir, func(msg string) {
			fmt.Println("  [OCR]", msg)
		})
		if oerr != nil {
			fmt.Fprintf(os.Stderr, "  [OCR UYARI] %v (OCR olmadan devam ediliyor)\n", oerr)
		} else {
			ocrEngine = ocr
			defer ocr.Close()
		}
	}

	fmt.Printf("Indeksleniyor: %s\nVeritabani:    %s\n", targetDir, db.Path())
	summary, err := pipeline.IndexDirectory(ctx, db, targetDir, pipeline.IndexOptions{
		Workers:  *workers,
		Verbose:  *verbose,
		Embedder: embedder,
		OCR:      ocrEngine,
	})
	if err != nil {
		fatal(err)
	}

	fmt.Printf("\nTamamlandi (%s)\n", summary.Duration.Round(time.Millisecond))
	fmt.Printf("  Taranan destekli dosya : %d\n", summary.Scanned)
	fmt.Printf("  Yeni/Guncel indekslenen: %d\n", summary.Indexed)
	fmt.Printf("  Tasinmis (hizli esleme): %d\n", summary.Moved)
	fmt.Printf("  Degismemis (atlanan)   : %d\n", summary.Skipped)
	fmt.Printf("  Hatali                 : %d\n", summary.Failed)
	fmt.Printf("  Yazilan metin parcasi  : %d\n", summary.ChunksWritten)
	fmt.Printf("  Yazilan vektor (chunk) : %d\n", summary.VectorsWritten)
	fmt.Printf("  Siniflandirilan dosya  : %d\n", summary.ClassifiedFiles)
	fmt.Printf("  Tespit edilen kopya    : %d\n", summary.DuplicatesFound)
}

func runSearch(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite veritabani dosya yolu")
	modelsDir := fs.String("models", onnx.DefaultModelsDir(), "ONNX model ve runtime onbellek klasoru")
	mode := fs.String("mode", "hybrid", "Arama modu: hybrid | fts | vector")
	limit := fs.Int("limit", 10, "Maksimum sonuc sayisi")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Kullanim: sfos-cli search [bayraklar] \"<arama sorgusu>\"")
		os.Exit(1)
	}
	query := strings.Join(fs.Args(), " ")
	searchMode := strings.ToLower(*mode)

	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		fatal(err)
	}
	defer db.Close()

	var (
		results  []storage.SearchResult
		queryVec []byte
	)

	if searchMode == "hybrid" || searchMode == "vector" {
		embedder, err := onnx.NewEmbedder(ctx, *modelsDir, func(msg string) {
			fmt.Println("  [AI]", msg)
		})
		if err != nil {
			fatal(fmt.Errorf("ONNX embedder baslatilamadi: %w", err))
		}
		defer embedder.Close()

		vec, err := embedder.EmbedQuery(query)
		if err != nil {
			fatal(fmt.Errorf("sorgu vektoru uretilemedi: %w", err))
		}
		queryVec = onnx.SerializeFloat32(vec)
	}

	start := time.Now()
	switch searchMode {
	case "fts":
		results, err = db.SearchFTS(ctx, query, *limit)
	case "vector":
		results, err = db.SearchVector(ctx, queryVec, *limit)
	case "hybrid":
		results, err = db.SearchHybridRRF(ctx, query, queryVec, *limit)
	default:
		fatal(fmt.Errorf("gecersiz arama modu: %q (hybrid, fts veya vector kullanin)", *mode))
	}
	elapsed := time.Since(start)
	if err != nil {
		fatal(err)
	}

	fmt.Printf("Sorgu: %q  |  Mod: %s  |  %d sonuc (%s)\n\n", query, searchMode, len(results), elapsed.Round(time.Microsecond))
	if len(results) == 0 {
		fmt.Println("Eslesen belge bulunamadi.")
		return
	}

	for i, r := range results {
		pageInfo := ""
		if r.PageNum > 0 {
			pageInfo = fmt.Sprintf(" (Sayfa %d)", r.PageNum)
		}
		scoreInfo := fmt.Sprintf("%s | skor: %.4f", r.MatchSource, r.Score)
		if searchMode == "hybrid" {
			scoreInfo = fmt.Sprintf("%s | rrf: %.4f | sem: %.2f | fts: %.2f", r.MatchSource, r.Score, r.SemanticScore, r.FTSScore)
		}
		fmt.Printf("%d. [ID:%d] %s%s  [%s]\n", i+1, r.FileID, r.Filename, pageInfo, scoreInfo)
		fmt.Printf("   Yol   : %s\n", r.Path)
		snippet := strings.ReplaceAll(strings.TrimSpace(r.Snippet), "\n", " ")
		fmt.Printf("   Ozet  : %s\n\n", snippet)
	}
}

func runCollections(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("collections", flag.ExitOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite veritabani dosya yolu")
	showFiles := fs.Bool("files", false, "Her koleksiyondaki siniflandirilmis dosyalari listele")
	_ = fs.Parse(args)

	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		fatal(err)
	}
	defer db.Close()

	cols, err := db.ListCollections(ctx)
	if err != nil {
		fatal(err)
	}

	fmt.Printf("Sanal Koleksiyonlar (%d):\n\n", len(cols))
	for _, c := range cols {
		vecStatus := "yok"
		if len(c.CentroidBlob) > 0 {
			vecStatus = "hazir"
		}
		fmt.Printf("  [%d] %-26s (%s, esik: %.2f, vektor: %s, dosya: %d)\n", c.ID, c.Name, c.Kind, c.Threshold, vecStatus, c.FileCount)
		if c.SeedQuery != "" && !*showFiles {
			fmt.Printf("      Tohum sorgu: %s\n", c.SeedQuery)
		}
		if *showFiles && c.FileCount > 0 {
			items, err := db.ListCollectionFiles(ctx, c.ID, 10)
			if err == nil {
				for _, it := range items {
					fmt.Printf("      - [ID:%d] %s (benzerlik: %.3f) -> %s\n", it.FileID, it.Filename, it.Score, it.Path)
				}
			}
		}
	}
}

func runDuplicates(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("duplicates", flag.ExitOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite veritabani dosya yolu")
	_ = fs.Parse(args)

	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		fatal(err)
	}
	defer db.Close()

	dups, err := db.ListDuplicatePairs(ctx, false)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("Mukerrer Dosya Ciftleri (%d):\n\n", len(dups))
	for i, d := range dups {
		fmt.Printf("%d. [%s | benzerlik: %.3f]\n", i+1, d.MatchType, d.Similarity)
		fmt.Printf("   A [ID:%d]: %s\n", d.FileIDA, d.PathA)
		fmt.Printf("   B [ID:%d]: %s\n\n", d.FileIDB, d.PathB)
	}
}

func runRename(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("rename", flag.ExitOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite veritabani dosya yolu")
	_ = fs.Parse(args)

	if fs.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "Kullanim: sfos-cli rename [-db yol] suggest <file_id> | apply <file_id> <yeni_ad> | revert <history_id>")
		os.Exit(1)
	}
	sub := strings.ToLower(fs.Arg(0))
	id, err := strconv.ParseInt(fs.Arg(1), 10, 64)
	if err != nil {
		fatal(fmt.Errorf("gecersiz ID: %w", err))
	}

	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		fatal(err)
	}
	defer db.Close()

	switch sub {
	case "suggest":
		sug, err := intelligence.SuggestRename(ctx, db, id)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Mevcut  : %s\nOnerilen: %s\nKategori: %s | Tarih: %s\n",
			sug.CurrentFilename, sug.SuggestedFilename, sug.CategoryLabel, sug.ExtractedDate)
	case "apply":
		if fs.NArg() < 3 {
			fatal(fmt.Errorf("yeni dosya adi belirtilmedi"))
		}
		hist, err := intelligence.ApplyRename(ctx, db, id, fs.Arg(2), "heuristic")
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Yeniden adlandirildi [HistoryID: %d]\n  Eski: %s\n  Yeni: %s\n", hist.ID, hist.OldPath, hist.NewPath)
	case "revert":
		hist, err := intelligence.RevertRename(ctx, db, id)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Geri alindi [HistoryID: %d]\n  Geri donulen: %s\n", hist.ID, hist.OldPath)
	default:
		fatal(fmt.Errorf("bilinmeyen rename alt komutu: %s", sub))
	}
}

func runStats(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite veritabani dosya yolu")
	_ = fs.Parse(args)

	db, err := storage.Open(ctx, *dbPath)
	if err != nil {
		fatal(err)
	}
	defer db.Close()

	stats, err := db.GetStats(ctx)
	if err != nil {
		fatal(err)
	}
	vecVer, _ := db.VecVersion(ctx)

	fmt.Printf("Semantic File OS — Indeks Durumu\n")
	fmt.Printf("  Veritabani           : %s\n", db.Path())
	fmt.Printf("  sqlite-vec surumu    : %s\n", vecVer)
	fmt.Printf("  Izlenen kok klasor   : %d\n", stats.RootCount)
	fmt.Printf("  Toplam dosya         : %d (indeksli: %d, hatali: %d)\n", stats.FileCount, stats.IndexedCount, stats.FailedCount)
	fmt.Printf("  Metin parcasi        : %d\n", stats.ChunkCount)
	fmt.Printf("  Vektor (chunk/dosya) : %d / %d\n", stats.VecChunkCount, stats.VecFileCount)
	fmt.Printf("  Sanal koleksiyon     : %d\n", stats.CollectionCount)
	fmt.Printf("  Toplam boyut         : %.2f MB\n", float64(stats.TotalBytes)/(1024*1024))
}

func printUsage() {
	fmt.Println(`Semantic File OS CLI (Faz 3 — ONNX + OCR + RRF + Dedup + Rename)

Kullanim:
  sfos-cli index [-db yol] [-models yol] [-no-embed] [-ocr=true] [-workers N] [-v] <klasor>
  sfos-cli search [-db yol] [-models yol] [-mode hybrid|fts|vector] [-limit N] "<sorgu>"
  sfos-cli collections [-db yol] [-files]
  sfos-cli duplicates [-db yol]
  sfos-cli rename [-db yol] suggest <file_id> | apply <file_id> <yeni_ad> | revert <history_id>
  sfos-cli stats [-db yol]`)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "Hata: %v\n", err)
	os.Exit(1)
}
