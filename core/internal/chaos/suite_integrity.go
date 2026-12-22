package chaos

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/intelligence"
	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/pipeline"
	"github.com/kadir/semantic-file-os/core/internal/storage"
	"lukechampine.com/blake3"
)

type UnindexedFileDetail struct {
	RelPath string `json:"rel_path"`
	Reason  string `json:"reason"`
}

type IntegrityResult struct {
	Passed                     bool                  `json:"passed"`
	IndexDurationMs            int64                 `json:"index_duration_ms"`
	ScannedFiles               int                   `json:"scanned_files"`
	IndexedFiles               int                   `json:"indexed_files"`
	FailedFiles                int                   `json:"failed_files"`
	UnindexedFiles             []UnindexedFileDetail `json:"unindexed_files"`
	UnauthorizedChanges        []string              `json:"unauthorized_changes"`
	FakeProjectViolations      []string              `json:"fake_project_violations"`
	PlainCodeViolations        []string              `json:"plain_code_violations"`
	AutoRenameOffRenamed       int                   `json:"auto_rename_off_renamed"`
	AutoRenameUnselectedRenamed int                  `json:"auto_rename_unselected_renamed"`
	AutoRenameSelectedRenamed  int                   `json:"auto_rename_selected_renamed"`
	LongPathsIndexed           int                   `json:"long_paths_indexed"`
	LongPathsTotal             int                   `json:"long_paths_total"`
	LockedFilesHandledClean    bool                  `json:"locked_files_handled_clean"`
	TextlessImagesInVecIndex   int                   `json:"textless_images_in_vec_index"`
	Findings                   []string              `json:"findings"`
}

// SnapshotDir computes a map of normalized relative path -> BLAKE3 hex hash for every file under rootDir.
func SnapshotDir(rootDir string) (map[string]string, error) {
	snap := make(map[string]string)
	err := walkLongSafe(rootDir, func(fullPath string, d fs.DirEntry) error {
		if d.IsDir() {
			return nil
		}
		h, err := hashFileLongSafe(fullPath)
		if err != nil {
			// Record unreadable/locked files with a sentinel rather than aborting
			snap[NormalizeRelPath(rootDir, fullPath)] = "ERR:" + err.Error()
			return nil
		}
		snap[NormalizeRelPath(rootDir, fullPath)] = h
		return nil
	})
	return snap, err
}

func walkLongSafe(root string, fn func(fullPath string, d fs.DirEntry) error) error {
	accessRoot := toLongPath(root)
	entries, err := os.ReadDir(accessRoot)
	if err != nil {
		return err
	}
	for _, e := range entries {
		child := filepath.Join(root, e.Name())
		if err := fn(child, e); err != nil {
			return err
		}
		if e.IsDir() {
			info, lerr := os.Lstat(toLongPath(child))
			if lerr == nil && isLinkOrReparsePoint(toLongPath(child), info) {
				continue
			}
			if err := walkLongSafe(child, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

func hashFileLongSafe(path string) (string, error) {
	f, err := os.Open(toLongPath(path))
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := blake3.New(32, nil)
	buf := make([]byte, 64*1024)
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RunIntegritySuite verifies:
// 1. Indexing never modifies or deletes any user file (before/after BLAKE3 snapshot).
// 2. Locked files held by another process do not crash or hang indexing.
// 3. Auto-rename NEVER touches any file inside fake-project (.git + package.json).
// 4. Reports whether .txt/.png assets inside plain-code-app (no .git/package.json) get auto-renamed.
// 5. Reports >260 char path indexing & textless image vector exclusion.
func RunIntegritySuite(
	ctx context.Context,
	sb *Sandbox,
	db *storage.DB,
	manifest *GeneratedManifest,
	embedder *onnx.Embedder,
	ocr parser.OCRProvider,
	selfExePath string,
) (*IntegrityResult, error) {
	res := &IntegrityResult{
		Passed:         true,
		LongPathsTotal: len(manifest.LongPathFiles),
	}

	// 1. Pre-index snapshot (before locking)
	beforeSnap, err := SnapshotDir(sb.CorpusDir)
	if err != nil {
		return nil, fmt.Errorf("pre-index snapshot: %w", err)
	}
	fakeProjBefore, err := SnapshotDir(manifest.FakeProjectDir)
	if err != nil {
		return nil, fmt.Errorf("fake-project pre-snapshot: %w", err)
	}
	plainCodeBefore, err := SnapshotDir(manifest.PlainCodeAppDir)
	if err != nil {
		return nil, fmt.Errorf("plain-code-app pre-snapshot: %w", err)
	}

	// 2. Spawn helper process to hold exclusive Windows locks on LockedFilePaths
	var lockCmd *exec.Cmd
	if selfExePath != "" && len(manifest.LockedFilePaths) > 0 {
		args := append([]string{"--hold-lock"}, manifest.LockedFilePaths...)
		lockCmd = exec.CommandContext(ctx, selfExePath, args...)
		if err := lockCmd.Start(); err == nil {
			time.Sleep(250 * time.Millisecond) // allow child to acquire FILE_SHARE_NONE locks
		} else {
			lockCmd = nil
		}
	}

	// 3. Run full corpus indexing
	indexStart := time.Now()
	summary, indexErr := pipeline.IndexDirectory(ctx, db, sb.CorpusDir, pipeline.IndexOptions{
		Embedder: embedder,
		OCR:      ocr,
	})
	res.IndexDurationMs = time.Since(indexStart).Milliseconds()

	if lockCmd != nil && lockCmd.Process != nil {
		_ = lockCmd.Process.Kill()
		_ = lockCmd.Wait()
	}

	if indexErr != nil {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("IndexDirectory hata dondu: %v", indexErr))
		return res, nil
	}

	res.ScannedFiles = summary.Scanned
	res.IndexedFiles = summary.Indexed
	res.FailedFiles = summary.Failed
	res.LockedFilesHandledClean = true

	// 4. Post-index snapshot: ZERO unauthorized changes allowed!
	afterSnap, err := SnapshotDir(sb.CorpusDir)
	if err != nil {
		return nil, fmt.Errorf("post-index snapshot: %w", err)
	}
	res.UnauthorizedChanges = diffSnapshots(beforeSnap, afterSnap)
	if len(res.UnauthorizedChanges) > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("KRITIK: Indeksleme sirasinda %d izinsiz dosya degisikligi tespit edildi", len(res.UnauthorizedChanges)))
	}

	// 5. Collect exact reasons for every unindexed/failed file in DB or skipped during scan
	allDBFiles, _ := db.ListAllFiles(ctx)
	dbByRel := make(map[string]storage.FileRecord, len(allDBFiles))
	for _, rec := range allDBFiles {
		dbByRel[NormalizeRelPath(sb.CorpusDir, rec.Path)] = rec
	}
	var sortedRels []string
	for rel := range afterSnap {
		sortedRels = append(sortedRels, rel)
	}
	sort.Strings(sortedRels)
	for _, rel := range sortedRels {
		if rec, ok := dbByRel[rel]; ok {
			if rec.Status != "indexed" {
				reason := rec.ErrorMessage
				if reason == "" {
					reason = "status=" + rec.Status
				}
				res.UnindexedFiles = append(res.UnindexedFiles, UnindexedFileDetail{
					RelPath: rel,
					Reason:  fmt.Sprintf("indeksleme hatasi (%s)", reason),
				})
			}
			continue
		}
		// Not in DB: determine whether ignored directory or unsupported extension
		reason := "desteklenmeyen uzanti (" + strings.ToLower(filepath.Ext(rel)) + ")"
		if strings.Contains(rel, "/.git/") || strings.HasPrefix(rel, ".git/") || strings.Contains(rel, "/node_modules/") {
			reason = "dislanan gelistirme klasoru (.git / node_modules)"
		}
		res.UnindexedFiles = append(res.UnindexedFiles, UnindexedFileDetail{
			RelPath: rel,
			Reason:  reason,
		})
	}

	// 6. Check >260 char long paths in DB
	for _, lp := range manifest.LongPathFiles {
		rec, _ := db.GetFileByPath(ctx, lp)
		if rec != nil && rec.Status == "indexed" {
			res.LongPathsIndexed++
		}
	}
	if res.LongPathsIndexed < res.LongPathsTotal {
		res.Findings = append(res.Findings, fmt.Sprintf("UYGULAMA HATASI: 260+ karakterli %d dosyadan yalnizca %d tanesi indekslenebildi", res.LongPathsTotal, res.LongPathsIndexed))
	}

	// 7. Check textless images did NOT enter vec_files
	for _, imgPath := range manifest.TextlessImages {
		rec, _ := db.GetFileByPath(ctx, imgPath)
		if rec != nil {
			if hasVec, err := db.HasFileVector(ctx, rec.ID); err == nil && hasVec {
				res.TextlessImagesInVecIndex++
			}
		}
	}
	if res.TextlessImagesInVecIndex > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("HATA: %d yazisiz gorsel vec_files vektor indeksine girdi", res.TextlessImagesInVecIndex))
	}

	// 8a. Regression: when auto_rename_enabled is OFF (default), ZERO files may be renamed!
	offRenamed, _, _ := intelligence.AutoRenameAllIndexed(ctx, db, nil)
	res.AutoRenameOffRenamed = offRenamed
	if offRenamed > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("HATA: Otomatik adlandirma kapaliyken %d dosya adlandirildi", offRenamed))
	}

	// 8b. Regression: enable auto_rename globally, opt-in ONLY CorpusDir (and verify fake-project + plain-code-app stay 0!)
	// Also test a separate unselected watched_root to prove auto-rename NEVER runs on unselected roots!
	unselectedDir := filepath.Join(sb.RootDir, "unselected-root")
	_ = os.MkdirAll(unselectedDir, 0o755)
	unselectedFile := filepath.Join(unselectedDir, "secilmemis_evrak.txt")
	_ = os.WriteFile(unselectedFile, []byte("2026-10-10 Secilmemis klasordeki fatura 5000 TL"), 0o644)
	_, _ = pipeline.IndexDirectory(ctx, db, unselectedDir, pipeline.IndexOptions{})
	unselectedBefore, _ := SnapshotDir(unselectedDir)

	_ = db.SetSetting(ctx, "auto_rename_enabled", "true")
	// Opt-in ONLY CorpusDir (leave unselectedDir with auto_rename=0!)
	roots, _ := db.ListWatchedRoots(ctx)
	for _, r := range roots {
		if strings.EqualFold(filepath.Clean(r.Path), filepath.Clean(sb.CorpusDir)) {
			_ = db.SetRootAutoRename(ctx, r.ID, true)
		}
	}

	selRenamed, _, _ := intelligence.AutoRenameAllIndexed(ctx, db, nil)
	res.AutoRenameSelectedRenamed = selRenamed

	unselectedAfter, _ := SnapshotDir(unselectedDir)
	unselDiffs := diffSnapshots(unselectedBefore, unselectedAfter)
	res.AutoRenameUnselectedRenamed = len(unselDiffs)
	if len(unselDiffs) > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("HATA: Otomatik adlandirma icin secilmeyen klasorde %d dosya degisti", len(unselDiffs)))
	}

	fakeProjAfter, err := SnapshotDir(manifest.FakeProjectDir)
	if err != nil {
		return nil, err
	}
	res.FakeProjectViolations = diffSnapshots(fakeProjBefore, fakeProjAfter)
	if len(res.FakeProjectViolations) > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("REGRESYON HATASI: fake-project icinde %d dosya degistirildi: %s",
			len(res.FakeProjectViolations), strings.Join(res.FakeProjectViolations, "; ")))
	}

	plainCodeAfter, err := SnapshotDir(manifest.PlainCodeAppDir)
	if err != nil {
		return nil, err
	}
	res.PlainCodeViolations = diffSnapshots(plainCodeBefore, plainCodeAfter)
	if len(res.PlainCodeViolations) > 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("REGRESYON HATASI: plain-code-app icinde %d dosya degistirildi: %s",
			len(res.PlainCodeViolations), strings.Join(res.PlainCodeViolations, "; ")))
	}

	// Revert all auto-renames and restore auto_rename_enabled=false so subsequent suites see clean original corpus
	_, _, _, _ = intelligence.RevertAllAutoRenames(ctx, db)
	_ = db.SetSetting(ctx, "auto_rename_enabled", "false")

	return res, nil
}

func diffSnapshots(before, after map[string]string) []string {
	var diffs []string
	for k, vBefore := range before {
		vAfter, exists := after[k]
		if !exists {
			diffs = append(diffs, "SILINDI/TASINDI: "+k)
		} else if vBefore != vAfter {
			diffs = append(diffs, "DEGISTI: "+k)
		}
	}
	for k := range after {
		if _, exists := before[k]; !exists {
			diffs = append(diffs, "EKLENDI/YENI_AD: "+k)
		}
	}
	sort.Strings(diffs)
	return diffs
}
