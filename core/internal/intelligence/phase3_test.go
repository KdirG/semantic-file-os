package intelligence

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

func TestCollectionCalibrationMarginDedupAndRenameLifecycle(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(tmpDir, "phase3.db"))
	if err != nil {
		t.Fatalf("Open DB failed: %v", err)
	}
	defer db.Close()

	// 1. Verify migration 003 calibrated semantic_rule thresholds to 0.85
	cols, err := db.ListCollections(ctx)
	if err != nil {
		t.Fatalf("ListCollections: %v", err)
	}
	for _, c := range cols {
		if c.Kind == "semantic_rule" && c.Threshold < 0.85 {
			t.Fatalf("expected calibrated threshold >= 0.85 for %q, got %.2f", c.Name, c.Threshold)
		}
	}

	rootID, err := db.EnsureWatchedRoot(ctx, tmpDir, false)
	if err != nil {
		t.Fatalf("EnsureWatchedRoot: %v", err)
	}

	// Create 3 real files on disk: A (invoice), B (exact duplicate of A), C (near-duplicate of A)
	pathA := filepath.Join(tmpDir, "scan_001.txt")
	pathB := filepath.Join(tmpDir, "copy_001.txt")
	pathC := filepath.Join(tmpDir, "near_001.txt")
	contentA := "22.12.2026 tarihli Kadikoy Yazilim Bakim Faturasi. KDV dahil 14.850 TL."
	_ = os.WriteFile(pathA, []byte(contentA), 0o644)
	_ = os.WriteFile(pathB, []byte(contentA), 0o644)
	_ = os.WriteFile(pathC, []byte(contentA+" (revize)"), 0o644)

	// Build unit vectors: vA == vB, vC has cosine ~0.99 with vA
	vA := make([]float32, onnx.EmbeddingDim)
	vA[0] = 1.0
	vC := make([]float32, onnx.EmbeddingDim)
	vC[0] = 0.99
	vC[1] = 0.141067 // sqrt(1 - 0.99^2)
	vC = onnx.L2Normalize(vC)

	blobA := onnx.SerializeFloat32(vA)
	blobC := onnx.SerializeFloat32(vC)

	idA, err := db.UpsertFileWithChunksAndVector(ctx, &storage.FileRecord{
		RootID: rootID, Path: pathA, Filename: "scan_001.txt", Ext: ".txt",
		SizeBytes: int64(len(contentA)), MtimeNS: 1000, ContentHash: "hash_exact_1", Status: "indexed", PageCount: 1,
	}, []storage.ChunkInput{{ChunkIndex: 0, PageNum: 1, Content: contentA, Embedding: blobA}}, blobA)
	if err != nil {
		t.Fatalf("upsert A: %v", err)
	}

	idB, err := db.UpsertFileWithChunksAndVector(ctx, &storage.FileRecord{
		RootID: rootID, Path: pathB, Filename: "copy_001.txt", Ext: ".txt",
		SizeBytes: int64(len(contentA)), MtimeNS: 1000, ContentHash: "hash_exact_1", Status: "indexed", PageCount: 1,
	}, []storage.ChunkInput{{ChunkIndex: 0, PageNum: 1, Content: contentA, Embedding: blobA}}, blobA)
	if err != nil {
		t.Fatalf("upsert B: %v", err)
	}

	idC, err := db.UpsertFileWithChunksAndVector(ctx, &storage.FileRecord{
		RootID: rootID, Path: pathC, Filename: "near_001.txt", Ext: ".txt",
		SizeBytes: int64(len(contentA) + 9), MtimeNS: 1000, ContentHash: "hash_near_2", Status: "indexed", PageCount: 1,
	}, []storage.ChunkInput{{ChunkIndex: 0, PageNum: 1, Content: contentA + " (revize)", Embedding: blobC}}, blobC)
	if err != nil {
		t.Fatalf("upsert C: %v", err)
	}

	// 2. Test 0.025 relative margin in ClassifyFile
	// Col 1 (Faturalar): cosine = 0.95 -> kept (#1)
	// Col 2 (Finans):    cosine = 0.86 -> dropped (0.95 - 0.86 = 0.09 > 0.025!)
	c1Vec := make([]float32, onnx.EmbeddingDim)
	c1Vec[0] = 0.95
	c1Vec[2] = 0.31225
	c1Vec = onnx.L2Normalize(c1Vec)

	c2Vec := make([]float32, onnx.EmbeddingDim)
	c2Vec[0] = 0.86
	c2Vec[3] = 0.51029
	c2Vec = onnx.L2Normalize(c2Vec)

	matches, err := ClassifyFile(ctx, db, idA, vA, []CollectionCentroid{
		{ID: cols[0].ID, Name: cols[0].Name, Threshold: 0.85, Vec: c1Vec},
		{ID: cols[4].ID, Name: cols[4].Name, Threshold: 0.85, Vec: c2Vec},
	}, 2)
	if err != nil {
		t.Fatalf("ClassifyFile: %v", err)
	}
	if len(matches) != 1 || matches[0].CollectionID != cols[0].ID {
		t.Fatalf("expected only #1 collection within 0.025 margin, got %+v", matches)
	}

	// 3. Test exact + semantic near-duplicate detection
	if _, err := DetectDuplicatesForFile(ctx, db, idB, "hash_exact_1", blobA); err != nil {
		t.Fatalf("DetectDuplicatesForFile B: %v", err)
	}
	if _, err := DetectDuplicatesForFile(ctx, db, idC, "hash_near_2", blobC); err != nil {
		t.Fatalf("DetectDuplicatesForFile C: %v", err)
	}
	dups, err := db.ListDuplicatePairs(ctx, false)
	if err != nil {
		t.Fatalf("ListDuplicatePairs: %v", err)
	}
	var hasExact, hasSemantic bool
	for _, d := range dups {
		if d.MatchType == "exact_hash" {
			hasExact = true
		}
		if d.MatchType == "semantic_near" && d.Similarity >= 0.95 {
			hasSemantic = true
		}
	}
	if !hasExact || !hasSemantic {
		t.Fatalf("expected both exact_hash and semantic_near duplicates, got %+v", dups)
	}

	// 4. Test Heuristic Rename Suggest -> Apply -> One-Click Revert
	sug, err := SuggestRename(ctx, db, idA)
	if err != nil {
		t.Fatalf("SuggestRename: %v", err)
	}
	if !strings.HasPrefix(sug.SuggestedFilename, "2026-12-22_Fatura_") || !strings.HasSuffix(sug.SuggestedFilename, ".txt") {
		t.Fatalf("unexpected rename suggestion: %q", sug.SuggestedFilename)
	}
	// Ensure SuggestRename did NOT touch disk
	if _, err := os.Stat(pathA); err != nil {
		t.Fatalf("SuggestRename must not modify file on disk: %v", err)
	}

	hist, err := ApplyRename(ctx, db, idA, sug.SuggestedFilename, "heuristic")
	if err != nil {
		t.Fatalf("ApplyRename: %v", err)
	}
	if _, err := os.Stat(hist.NewPath); err != nil {
		t.Fatalf("renamed file missing on disk: %v", err)
	}

	reverted, err := RevertRename(ctx, db, hist.ID)
	if err != nil {
		t.Fatalf("RevertRename: %v", err)
	}
	if reverted.Status != "reverted" {
		t.Fatalf("expected status=reverted, got %q", reverted.Status)
	}
	if _, err := os.Stat(pathA); err != nil {
		t.Fatalf("original file not restored on disk: %v", err)
	}
}

func TestAutoRenameSafetyLoopPreventionAndBulkRevert(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(tmpDir, "autorename.db"))
	if err != nil {
		t.Fatalf("Open DB: %v", err)
	}
	defer db.Close()

	// Safety checks
	if IsSafeForAutoRename(filepath.Join(tmpDir, "app.exe"), "app.exe", ".exe") {
		t.Fatalf("expected .exe to be excluded from auto-rename")
	}
	if IsSafeForAutoRename(filepath.Join(tmpDir, ".git", "notes.txt"), "notes.txt", ".txt") {
		t.Fatalf("expected .git path to be excluded from auto-rename")
	}
	if IsSafeForAutoRename(filepath.Join(tmpDir, "node_modules", "pkg.txt"), "pkg.txt", ".txt") {
		t.Fatalf("expected node_modules path to be excluded from auto-rename")
	}
	if IsSafeForAutoRename(filepath.Join(tmpDir, "2026-12-22_Fatura_Acme.pdf"), "2026-12-22_Fatura_Acme.pdf", ".pdf") {
		t.Fatalf("expected already YYYY-MM-DD_ formatted file to be excluded")
	}

	rootID, _ := db.EnsureWatchedRoot(ctx, tmpDir, false)
	origPath := filepath.Join(tmpDir, "belge_ham.txt")
	content := "22.12.2026 tarihli Kadikoy Yazilim Faturasi 14850 TL"
	_ = os.WriteFile(origPath, []byte(content), 0o644)

	fid, err := db.UpsertFileWithChunks(ctx, &storage.FileRecord{
		RootID: rootID, Path: origPath, Filename: "belge_ham.txt", Ext: ".txt",
		SizeBytes: int64(len(content)), MtimeNS: 1000, ContentHash: "h_auto_1", Status: "indexed", PageCount: 1,
	}, []storage.ChunkInput{{ChunkIndex: 0, PageNum: 1, Content: content}})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// 0a. When auto_rename_enabled is OFF (default), ZERO files may be renamed!
	if rOff, _, err := AutoRenameAllIndexed(ctx, db, nil); err != nil || rOff != 0 {
		t.Fatalf("expected 0 renames when auto_rename_enabled=false, got %d (err=%v)", rOff, err)
	}

	// 0b. When auto_rename_enabled is ON, but root is NOT opted in, ZERO files may be renamed!
	_ = db.SetSetting(ctx, "auto_rename_enabled", "true")
	if rNoRoot, _, err := AutoRenameAllIndexed(ctx, db, nil); err != nil || rNoRoot != 0 {
		t.Fatalf("expected 0 renames when root.auto_rename=false, got %d (err=%v)", rNoRoot, err)
	}

	// Opt-in this specific root
	_ = db.SetRootAutoRename(ctx, rootID, true)

	// 1. Bulk auto-rename renames the eligible file
	renamed, _, err := AutoRenameAllIndexed(ctx, db, nil)
	if err != nil || renamed != 1 {
		t.Fatalf("expected 1 auto-renamed file, got %d (err=%v)", renamed, err)
	}

	// 2. Second pass must NOT rename again (fsnotify loop prevention)
	hist2, didRename2, err := TryAutoRenameFile(ctx, db, fid)
	if err != nil || didRename2 || hist2 != nil {
		t.Fatalf("expected second auto-rename to be skipped, got renamed=%v err=%v", didRename2, err)
	}

	// 3. Bulk revert restores original path on disk
	revCount, failCount, _, err := RevertAllAutoRenames(ctx, db)
	if err != nil || revCount != 1 || failCount != 0 {
		t.Fatalf("expected 1 reverted and 0 failed, got rev=%d fail=%d err=%v", revCount, failCount, err)
	}
	if _, err := os.Stat(origPath); err != nil {
		t.Fatalf("expected original file restored at %s: %v", origPath, err)
	}
}
