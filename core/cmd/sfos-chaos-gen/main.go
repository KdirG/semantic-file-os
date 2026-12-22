package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/chaos"
	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

func main() {
	// Internal helper modes spawned by sfos-chaos-gen itself for Windows lock & crash tests
	if len(os.Args) >= 3 && os.Args[1] == "--hold-lock" {
		runHoldLockHelper(os.Args[2:])
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == "--crash-rename-worker" {
		if err := chaos.RunCrashRenameWorker(context.Background(), os.Args[2]); err != nil {
			fmt.Fprintf(os.Stderr, "crash-rename-worker: %v\n", err)
			os.Exit(1)
		}
		return
	}

	smallFlag := flag.Bool("small", false, "Kucuk korpus (~300 dosya, 10sn yuk testi)")
	fullFlag := flag.Bool("full", false, "Buyuk korpus (10.000+ dosya + 500 MB log, 30sn yuk testi)")
	seed := flag.Uint64("seed", 42, "Deterministik uretim tohumu")
	withONNX := flag.Bool("with-onnx", false, "ONNX embedding + Hibrit RRF aramasini da olc")
	loadDur := flag.Duration("load-duration", 0, "500 dosya/sn yuk testi suresi (varsayilan: small=10s, full=30s)")
	daemonBin := flag.String("daemon-bin", "", "sfos-daemon.exe dosya yolu")
	reportDir := flag.String("report-dir", "", "report.json ve report.md ciktilarinin yazilacagi klasor")
	targetArg := flag.String("target", "", "Harici hedef klasor (GUVENLIK: her zaman reddedilir)")
	flag.Parse()

	// Hard safety rule: refuse any external target directory!
	if err := chaos.ValidateNoExternalTarget(*targetArg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if flag.NArg() > 0 {
		if err := chaos.ValidateNoExternalTarget(flag.Arg(0)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}

	mode := chaos.ModeSmall
	if *fullFlag {
		mode = chaos.ModeFull
	} else if *smallFlag {
		mode = chaos.ModeSmall
	}

	dur := *loadDur
	if dur <= 0 {
		if mode == chaos.ModeFull {
			dur = 30 * time.Second
		} else {
			dur = 10 * time.Second
		}
	}

	ctx := context.Background()

	// Create strictly isolated sandbox inside os.TempDir()
	sb, err := chaos.CreateSandbox()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Sandbox olusturulamadi: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if cerr := sb.SafeCleanup(); cerr != nil {
			fmt.Fprintf(os.Stderr, "[UYARI] Sandbox temizlik hatasi: %v\n", cerr)
		}
	}()

	fmt.Printf("sfos-chaos-gen baslatildi | mod=%s seed=%d sandbox=%s\n", mode, *seed, sb.RootDir)

	manifest, err := chaos.GenerateCorpus(sb, mode, *seed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Korpus uretim hatasi: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Korpus uretildi: %d dosya\n", manifest.TotalFiles)

	db, err := storage.Open(ctx, sb.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Test DB acilamadi: %v\n", err)
		os.Exit(1)
	}

	var (
		embedder *onnx.Embedder
		ocr      parser.OCRProvider
	)
	if *withONNX {
		emb, eerr := onnx.NewEmbedder(ctx, onnx.DefaultModelsDir(), func(msg string) {
			fmt.Println("  [AI]", msg)
		})
		if eerr != nil {
			fmt.Fprintf(os.Stderr, "ONNX embedder baslatilamadi: %v\n", eerr)
			_ = db.Close()
			os.Exit(1)
		}
		embedder = emb
		defer embedder.Close()
	}

	selfExe, _ := os.Executable()

	// Suite 1: Integrity, Fake Project, Plain Code App, Locked Files, Long Paths
	fmt.Println("[1/4] Butunluk, kilitli dosya ve sahte proje testi...")
	intRes, err := chaos.RunIntegritySuite(ctx, sb, db, manifest, embedder, ocr, selfExe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Integrity suite error: %v\n", err)
		_ = db.Close()
		os.Exit(1)
	}

	// Suite 2: Full-Corpus 30 Turkish Search Queries (FTS5 & Hybrid RRF reported separately)
	fmt.Println("[2/4] 30 Turkce sorgu arama kalitesi testi (tum korpus)...")
	searchRes, err := chaos.RunSearchQualitySuite(ctx, db, manifest, embedder)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Search suite error: %v\n", err)
		_ = db.Close()
		os.Exit(1)
	}
	_ = db.Close()

	// Suite 3: Rename, Undo & Mid-Batch Forced Kill Recovery
	fmt.Println("[3/4] Adlandirma, geri alma ve zorla kapatma kurtarma testi...")
	renameRes, err := chaos.RunRenameAndCrashSuite(ctx, sb, selfExe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Rename/Crash suite error: %v\n", err)
		os.Exit(1)
	}

	// Suite 4: Daemon Load Test (500 files/sec)
	daemonPath := resolveDaemonBin(*daemonBin, selfExe)
	fmt.Printf("[4/4] Daemon yuk testi (500 dosya/sn, %s, binary=%s)...\n", dur, daemonPath)
	loadRes, err := chaos.RunDaemonLoadSuite(ctx, sb, daemonPath, dur)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Load suite error: %v\n", err)
		os.Exit(1)
	}

	allFindings := make([]string, 0)
	allFindings = append(allFindings, intRes.Findings...)
	allFindings = append(allFindings, renameRes.Findings...)
	allFindings = append(allFindings, searchRes.Findings...)
	allFindings = append(allFindings, loadRes.Findings...)

	overallPassed := intRes.Passed && renameRes.Passed && searchRes.Passed && loadRes.Passed

	report := &chaos.FullReport{
		Timestamp:     chaos.NowISO(),
		Mode:          mode,
		Seed:          *seed,
		SandboxRoot:   sb.RootDir,
		OverallPassed: overallPassed,
		Manifest:      manifest,
		Integrity:     intRes,
		RenameCrash:   renameRes,
		Search:        searchRes,
		Load:          loadRes,
		AllFindings:   allFindings,
	}

	outDir := *reportDir
	if outDir == "" {
		outDir = filepath.Join(os.TempDir(), "sfos-chaos-last-report")
	}
	jsonPath, mdPath, err := chaos.WriteReports(outDir, report)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Rapor yazilamadi: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("\nRaporlar yazildi:\n  JSON: %s\n  MD  : %s\n", jsonPath, mdPath)
	if !overallPassed {
		fmt.Println("\nSONUC: FAIL (Bazi testler basarisiz — ayrintilar raporda)")
		os.Exit(1)
	}
	fmt.Println("\nSONUC: PASS")
}

func resolveDaemonBin(explicit, selfExe string) string {
	if explicit != "" {
		return explicit
	}
	exeName := "sfos-daemon"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	candidates := []string{
		filepath.Join(filepath.Dir(selfExe), exeName),
		filepath.Join("bin", exeName),
		filepath.Join("core", "bin", exeName),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	return exeName
}
