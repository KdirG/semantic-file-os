package pipeline

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/chunker"
	"github.com/kadir/semantic-file-os/core/internal/intelligence"
	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/storage"
	"github.com/kadir/semantic-file-os/core/internal/watcher"
)

var defaultIgnoredDirs = map[string]struct{}{
	".git":                      {},
	".hg":                       {},
	".svn":                      {},
	".sfos":                     {},
	"node_modules":              {},
	"__pycache__":               {},
	"target":                    {},
	"bin":                       {},
	"obj":                       {},
	"$recycle.bin":              {},
	"system volume information": {},
}

type Event struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

type IndexOptions struct {
	Workers  int
	Verbose  bool
	Embedder *onnx.Embedder
	OCR      parser.OCRProvider
	OnEvent  func(Event)
}

type IndexSummary struct {
	RootPath        string
	Scanned         int
	Indexed         int
	Moved           int
	Skipped         int
	Failed          int
	ChunksWritten   int
	VectorsWritten  int
	ClassifiedFiles int
	DuplicatesFound int
	Duration        time.Duration
}

type fileJob struct {
	path      string
	name      string
	ext       string
	sizeBytes int64
	mtimeNS   int64
}

type parsedResult struct {
	rec    *storage.FileRecord
	chunks []storage.ChunkInput
	moved  bool
	err    error
}

// IndexDirectory walks rootDir, skips unchanged files via (size, mtime), detects moved files via BLAKE3 hash,
// parses/OCRs modified files with a bounded worker pool, embeds chunks & document centroids via ONNX,
// classifies into virtual collections, and detects exact/semantic duplicates.
func IndexDirectory(ctx context.Context, db *storage.DB, rootDir string, opts IndexOptions) (*IndexSummary, error) {
	start := time.Now()
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve path: %w", err)
	}

	isNetwork := strings.HasPrefix(absRoot, `\\`)
	rootID, err := db.EnsureWatchedRoot(ctx, absRoot, isNetwork)
	if err != nil {
		return nil, err
	}

	var centroids []intelligence.CollectionCentroid
	if opts.Embedder != nil {
		centroids, err = intelligence.SyncCollectionCentroids(ctx, db, opts.Embedder)
		if err != nil {
			return nil, fmt.Errorf("sync collection centroids: %w", err)
		}
	}

	workers := opts.Workers
	if workers <= 0 {
		workers = runtime.NumCPU() / 2
		if workers < 1 {
			workers = 1
		}
		if workers > 4 {
			workers = 4
		}
	}

	summary := &IndexSummary{RootPath: absRoot}

	jobs := make(chan fileJob, workers*4)
	results := make(chan parsedResult, workers*4)

	var wg sync.WaitGroup
	chunkOpts := chunker.DefaultOptions()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				results <- processFile(ctx, db, rootID, job, chunkOpts, opts.OCR)
			}
		}()
	}

	go func() {
		wg.Wait()
		close(results)
	}()

	walkErrCh := make(chan error, 1)
	go func() {
		defer close(jobs)
		walkErrCh <- filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if path != absRoot {
					if _, ignored := defaultIgnoredDirs[strings.ToLower(name)]; ignored {
						return filepath.SkipDir
					}
				}
				return nil
			}

			if isTempOrHiddenNoise(name) || !parser.IsSupported(path) {
				return nil
			}
			// Protect OneDrive Files On-Demand: never trigger cloud download
			if watcher.IsCloudPlaceholder(path) {
				summary.Skipped++
				return nil
			}

			info, err := d.Info()
			if err != nil {
				return nil
			}

			summary.Scanned++

			existing, err := db.GetFileByPath(ctx, path)
			if err == nil && existing != nil &&
				existing.Status == "indexed" &&
				existing.SizeBytes == info.Size() &&
				existing.MtimeNS == info.ModTime().UnixNano() {
				if opts.Embedder == nil {
					summary.Skipped++
					return nil
				}
				if hasVec, verr := db.HasFileVector(ctx, existing.ID); verr == nil && hasVec {
					summary.Skipped++
					return nil
				}
			}

			select {
			case jobs <- fileJob{
				path:      path,
				name:      name,
				ext:       strings.ToLower(filepath.Ext(name)),
				sizeBytes: info.Size(),
				mtimeNS:   info.ModTime().UnixNano(),
			}:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		})
	}()

	for res := range results {
		persistResult(ctx, db, res, centroids, opts, summary)
	}

	if err := <-walkErrCh; err != nil {
		return summary, err
	}

	summary.Duration = time.Since(start)
	emit(opts.OnEvent, "index_completed", map[string]any{
		"root":       summary.RootPath,
		"indexed":    summary.Indexed,
		"moved":      summary.Moved,
		"skipped":    summary.Skipped,
		"duplicates": summary.DuplicatesFound,
		"duration_ms": summary.Duration.Milliseconds(),
	})
	return summary, nil
}

// IndexSingleFile indexes or relinks (move detection) a single file triggered by fsnotify watcher.
func IndexSingleFile(ctx context.Context, db *storage.DB, rootID int64, path string, opts IndexOptions) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() || !parser.IsSupported(path) || isTempOrHiddenNoise(info.Name()) {
		return nil
	}
	if watcher.IsCloudPlaceholder(path) {
		return nil
	}

	existing, err := db.GetFileByPath(ctx, path)
	if err == nil && existing != nil &&
		existing.Status == "indexed" &&
		existing.SizeBytes == info.Size() &&
		existing.MtimeNS == info.ModTime().UnixNano() {
		if opts.Embedder == nil {
			return nil
		}
		if hasVec, verr := db.HasFileVector(ctx, existing.ID); verr == nil && hasVec {
			return nil
		}
	}

	var centroids []intelligence.CollectionCentroid
	if opts.Embedder != nil {
		centroids, _ = intelligence.SyncCollectionCentroids(ctx, db, opts.Embedder)
	}

	job := fileJob{
		path:      path,
		name:      info.Name(),
		ext:       strings.ToLower(filepath.Ext(info.Name())),
		sizeBytes: info.Size(),
		mtimeNS:   info.ModTime().UnixNano(),
	}

	res := processFile(ctx, db, rootID, job, chunker.DefaultOptions(), opts.OCR)
	summary := &IndexSummary{}
	persistResult(ctx, db, res, centroids, opts, summary)
	return res.err
}

func processFile(ctx context.Context, db *storage.DB, rootID int64, job fileJob, chunkOpts chunker.Options, ocr parser.OCRProvider) parsedResult {
	rec := &storage.FileRecord{
		RootID:    rootID,
		Path:      job.path,
		Filename:  job.name,
		Ext:       job.ext,
		SizeBytes: job.sizeBytes,
		MtimeNS:   job.mtimeNS,
		Status:    "indexed",
	}

	hash, err := parser.HashFile(job.path)
	if err != nil {
		rec.Status = "failed"
		rec.ErrorMessage = err.Error()
		return parsedResult{rec: rec, err: err}
	}
	rec.ContentHash = hash

	// Move/rename fast-path: if a missing file shares the exact BLAKE3 hash, relink without re-parsing/re-embedding!
	if missing, merr := db.FindMissingByHash(ctx, hash); merr == nil && missing != nil {
		if mvErr := db.MoveFileRecord(ctx, missing.ID, job.path, job.name, job.ext, job.mtimeNS); mvErr == nil {
			rec.ID = missing.ID
			return parsedResult{rec: rec, moved: true}
		}
	}

	doc, err := parser.ParseFileWithOCR(job.path, ocr)
	if err != nil {
		rec.Status = "failed"
		rec.ErrorMessage = err.Error()
		return parsedResult{rec: rec, err: err}
	}

	rec.MimeType = doc.MimeType
	rec.PageCount = doc.PageCount
	rec.OCRUsed = doc.OCRUsed
	chunks := chunker.ChunkDocument(doc, chunkOpts)

	return parsedResult{rec: rec, chunks: chunks}
}

func persistResult(ctx context.Context, db *storage.DB, res parsedResult, centroids []intelligence.CollectionCentroid, opts IndexOptions, summary *IndexSummary) {
	if res.moved {
		summary.Moved++
		if opts.Verbose {
			fmt.Printf("  [TASINDI] %s (hash eslesti, yeniden indekslenmedi)\n", res.rec.Filename)
		}
		emit(opts.OnEvent, "file_moved", map[string]any{
			"file_id":  res.rec.ID,
			"path":     res.rec.Path,
			"filename": res.rec.Filename,
		})
		return
	}

	if res.err != nil {
		summary.Failed++
		if opts.Verbose {
			fmt.Printf("  [HATA] %s: %v\n", res.rec.Filename, res.err)
		}
	}

	var (
		fileCentroid     []float32
		fileCentroidBlob []byte
	)

	// Rule A: Textless images (OCR extracted < 15 runes) are NOT added to vector index;
	// keep a lightweight filename-only chunk so FTS5 keyword search still finds them by filename.
	skipVectors := false
	if isImageExt(res.rec.Ext) {
		var totalText strings.Builder
		for _, c := range res.chunks {
			totalText.WriteString(strings.TrimSpace(c.Content))
		}
		if len([]rune(strings.TrimSpace(totalText.String()))) < 15 {
			skipVectors = true
			if len(res.chunks) == 0 {
				res.chunks = []storage.ChunkInput{{ChunkIndex: 0, PageNum: 1, Content: ""}}
			}
		}
	}

	if res.err == nil && opts.Embedder != nil && !skipVectors && len(res.chunks) > 0 {
		chunkVecs := make([][]float32, 0, len(res.chunks))
		for i := range res.chunks {
			vec, embErr := opts.Embedder.EmbedPassage(res.chunks[i].Content)
			if embErr != nil {
				if opts.Verbose {
					fmt.Printf("  [EMBED HATA] %s chunk %d: %v\n", res.rec.Filename, i, embErr)
				}
				continue
			}
			res.chunks[i].Embedding = onnx.SerializeFloat32(vec)
			chunkVecs = append(chunkVecs, vec)
		}
		if len(chunkVecs) > 0 {
			fileCentroid = onnx.CentroidL2(chunkVecs)
			fileCentroidBlob = onnx.SerializeFloat32(fileCentroid)
			summary.VectorsWritten += len(chunkVecs)
		}
	}

	fileID, err := db.UpsertFileWithChunksAndVector(ctx, res.rec, res.chunks, fileCentroidBlob)
	if err != nil {
		summary.Failed++
		if opts.Verbose {
			fmt.Printf("  [DB HATA] %s: %v\n", res.rec.Filename, err)
		}
		return
	}

	if res.err != nil {
		return
	}

	summary.Indexed++
	summary.ChunksWritten += len(res.chunks)

	var matchedNames []string
	if len(fileCentroid) > 0 && len(centroids) > 0 {
		matches, cerr := intelligence.ClassifyFile(ctx, db, fileID, fileCentroid, centroids, 2)
		if cerr == nil && len(matches) > 0 {
			summary.ClassifiedFiles++
			for _, m := range matches {
				for _, c := range centroids {
					if c.ID == m.CollectionID {
						matchedNames = append(matchedNames, fmt.Sprintf("%s:%.2f", c.Name, m.Score))
						break
					}
				}
			}
		}
	}

	// Automatic exact (BLAKE3) + semantic (>= 0.95) duplicate detection
	dups, derr := intelligence.DetectDuplicatesForFile(ctx, db, fileID, res.rec.ContentHash, fileCentroidBlob)
	if derr == nil && len(dups) > 0 {
		summary.DuplicatesFound += len(dups)
		for _, d := range dups {
			emit(opts.OnEvent, "duplicate_found", map[string]any{
				"file_id":       fileID,
				"other_file_id": d.OtherFileID,
				"match_type":    d.MatchType,
				"similarity":    d.Similarity,
			})
		}
	}

	emit(opts.OnEvent, "file_indexed", map[string]any{
		"file_id":     fileID,
		"path":        res.rec.Path,
		"filename":    res.rec.Filename,
		"chunks":      len(res.chunks),
		"ocr_used":    res.rec.OCRUsed,
		"collections": matchedNames,
	})

	// Optional Auto-Rename in watched roots (with loop prevention & strict safety filter)
	if db.IsAutoRenameEnabled(ctx) {
		if hist, renamed, rerr := intelligence.TryAutoRenameFile(ctx, db, fileID); rerr == nil && renamed && hist != nil {
			emit(opts.OnEvent, "rename_applied", map[string]any{
				"history_id":   hist.ID,
				"file_id":      hist.FileID,
				"old_path":     hist.OldPath,
				"new_path":     hist.NewPath,
				"suggested_by": hist.SuggestedBy,
			})
		}
	}

	if opts.Verbose {
		ocrTag := ""
		if res.rec.OCRUsed {
			ocrTag = " [OCR]"
		}
		dupTag := ""
		if len(dups) > 0 {
			dupTag = fmt.Sprintf(" [KOPYA:%d]", len(dups))
		}
		if len(matchedNames) > 0 {
			fmt.Printf("  [OK]%s%s %s (%d parca) -> [%s]\n", ocrTag, dupTag, res.rec.Filename, len(res.chunks), strings.Join(matchedNames, ", "))
		} else {
			fmt.Printf("  [OK]%s%s %s (%d parca)\n", ocrTag, dupTag, res.rec.Filename, len(res.chunks))
		}
	}
}

func emit(fn func(Event), evType string, payload map[string]any) {
	if fn != nil {
		fn(Event{Type: evType, Payload: payload})
	}
}

func isImageExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

func isTempOrHiddenNoise(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "~$") ||
		strings.HasSuffix(lower, ".tmp") ||
		strings.HasSuffix(lower, ".part") ||
		strings.HasSuffix(lower, ".crdownload")
}
