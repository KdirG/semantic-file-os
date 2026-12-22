package chaos

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/intelligence"
	"github.com/kadir/semantic-file-os/core/internal/pipeline"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

type RenameCrashResult struct {
	Passed                bool     `json:"passed"`
	AutoRenamedCount      int      `json:"auto_renamed_count"`
	BulkRevertedCount     int      `json:"bulk_reverted_count"`
	RoundTripDiffCount    int      `json:"round_trip_diff_count"`
	CrashKilledAfterCount int      `json:"crash_killed_after_count"`
	DBIntegrityOK         bool     `json:"db_integrity_ok"`
	LostFilesAfterCrash   []string `json:"lost_files_after_crash"`
	DesyncedDBPaths       []string `json:"desynced_db_paths"`
	RecoveredAfterCrash   int      `json:"recovered_after_crash"`
	Findings              []string `json:"findings"`
}

// RunRenameAndCrashSuite tests:
// 1. Clean auto-rename + bulk revert round-trip (before/after hash & path identity).
// 2. Killing a real child process mid-batch rename and verifying DB integrity, zero lost files,
//    disk-DB consistency, and clean bulk recovery.
func RunRenameAndCrashSuite(ctx context.Context, sb *Sandbox, selfExePath string) (*RenameCrashResult, error) {
	res := &RenameCrashResult{Passed: true}

	// Sub-sandbox for isolated rename & crash testing
	workDir := filepath.Join(sb.RootDir, "rename-crash-test")
	dbPath := filepath.Join(sb.RootDir, "rename-crash.db")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}

	// Create 25 clean test documents
	for i := 1; i <= 25; i++ {
		p := filepath.Join(workDir, fmt.Sprintf("evrak_%02d.txt", i))
		body := fmt.Sprintf("2026-09-%02d tarihli deneme faturasi #%d. Kurum: Test Sirketi %d. Tutar: %d TL.", (i%28)+1, i, i, i*1000)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return nil, err
		}
	}

	beforeSnap, err := SnapshotDir(workDir)
	if err != nil {
		return nil, err
	}

	db, err := storage.Open(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	if _, err := pipeline.IndexDirectory(ctx, db, workDir, pipeline.IndexOptions{}); err != nil {
		_ = db.Close()
		return nil, err
	}

	// Explicitly opt-in auto-rename for this isolated test root
	_ = db.SetSetting(ctx, "auto_rename_enabled", "true")
	if roots, rerr := db.ListWatchedRoots(ctx); rerr == nil {
		for _, r := range roots {
			_ = db.SetRootAutoRename(ctx, r.ID, true)
		}
	}

	// Part 1: Normal Auto-Rename -> Bulk Revert round-trip
	renamed, _, err := intelligence.AutoRenameAllIndexed(ctx, db, nil)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	res.AutoRenamedCount = renamed

	reverted, failed, _, err := intelligence.RevertAllAutoRenames(ctx, db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	res.BulkRevertedCount = reverted
	if failed > 0 || reverted != renamed {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("Toplu geri alma uyumsuz: adlandirilan=%d, geri alinan=%d, hatali=%d", renamed, reverted, failed))
	}

	afterRoundTrip, err := SnapshotDir(workDir)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	rtDiffs := diffSnapshots(beforeSnap, afterRoundTrip)
	res.RoundTripDiffCount = len(rtDiffs)
	if len(rtDiffs) > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("Adlandirma+Geri Alma sonrasi %d dosya farki kaldi", len(rtDiffs)))
	}

	_ = db.Close()

	// Part 2: Mid-operation forced kill (TerminateProcess) during batch rename
	if selfExePath != "" {
		cmd := exec.CommandContext(ctx, selfExePath, "--crash-rename-worker", dbPath)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}

		killed := false
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "RENAMED ") {
				res.CrashKilledAfterCount++
				// Force-kill mid-batch after 6 renames!
				if res.CrashKilledAfterCount >= 6 {
					_ = cmd.Process.Kill()
					killed = true
					break
				}
			}
		}
		if !killed && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}

	// Re-open DB after forced crash and verify integrity & recovery!
	db2, err := storage.Open(ctx, dbPath)
	if err != nil {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("KRITIK: Zorla kapatma sonrasi SQLite acilamadi: %v", err))
		return res, nil
	}
	defer db2.Close()

	res.DBIntegrityOK = true

	// Verify every indexed file in DB still exists on disk
	indexedFiles, err := db2.ListIndexedFilesInWatchedRoots(ctx)
	if err != nil {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("ListIndexedFilesInWatchedRoots hatasi: %v", err))
		return res, nil
	}
	for _, f := range indexedFiles {
		if _, statErr := os.Stat(f.Path); os.IsNotExist(statErr) {
			res.DesyncedDBPaths = append(res.DesyncedDBPaths, f.Path)
		}
	}
	if len(res.DesyncedDBPaths) > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("UYGULAMA HATASI: Zorla kapatma sonrasi %d dosya DB'deki yolda bulunamadi (disk-DB uyumsuzlugu)", len(res.DesyncedDBPaths)))
	}

	// Verify total file count on disk did not drop (no lost files!)
	diskAfterCrash, _ := SnapshotDir(workDir)
	if len(diskAfterCrash) != len(beforeSnap) {
		res.Passed = false
		res.LostFilesAfterCrash = append(res.LostFilesAfterCrash, fmt.Sprintf("Beklenen %d dosya, diskte %d dosya var", len(beforeSnap), len(diskAfterCrash)))
	}

	// Recover via RevertAllAutoRenames
	recCount, recFail, _, _ := intelligence.RevertAllAutoRenames(ctx, db2)
	res.RecoveredAfterCrash = recCount
	if recFail > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("Kurtarma geri almasinda %d hata olustu", recFail))
	}

	afterRecovery, _ := SnapshotDir(workDir)
	if recDiffs := diffSnapshots(beforeSnap, afterRecovery); len(recDiffs) > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("Kurtarma sonrasi %d dosya orijinal haline donemedi: %s", len(recDiffs), strings.Join(recDiffs, "; ")))
	}

	return res, nil
}

// RunCrashRenameWorker is invoked in a child process and intentionally pauses briefly between renames
// so the parent test can force-kill it mid-batch.
func RunCrashRenameWorker(ctx context.Context, dbPath string) error {
	db, err := storage.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	files, err := db.ListIndexedFilesInWatchedRoots(ctx)
	if err != nil {
		return err
	}
	for _, f := range files {
		if _, renamed, err := intelligence.TryAutoRenameFile(ctx, db, f.ID); err == nil && renamed {
			fmt.Printf("RENAMED %d\n", f.ID)
			time.Sleep(15 * time.Millisecond)
		}
	}
	return nil
}
