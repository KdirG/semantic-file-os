package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type WatchedRoot struct {
	ID            int64  `json:"id"`
	Path          string `json:"path"`
	IsNetwork     bool   `json:"is_network"`
	PollIntervalS int    `json:"poll_interval_s"`
	Enabled       bool   `json:"enabled"`
	AutoRename    bool   `json:"auto_rename"`
	CreatedAt     int64  `json:"created_at"`
}

type DuplicatePairRecord struct {
	FileIDA    int64   `json:"file_id_a"`
	PathA      string  `json:"path_a"`
	FilenameA  string  `json:"filename_a"`
	FileIDB    int64   `json:"file_id_b"`
	PathB      string  `json:"path_b"`
	FilenameB  string  `json:"filename_b"`
	MatchType  string  `json:"match_type"`
	Similarity float64 `json:"similarity"`
	Dismissed  bool    `json:"dismissed"`
	DetectedAt int64   `json:"detected_at"`
}

type RenameHistoryRecord struct {
	ID          int64  `json:"id"`
	FileID      int64  `json:"file_id"`
	OldPath     string `json:"old_path"`
	NewPath     string `json:"new_path"`
	SuggestedBy string `json:"suggested_by"`
	Status      string `json:"status"`
	AppliedAt   int64  `json:"applied_at"`
	RevertedAt  int64  `json:"reverted_at,omitempty"`
}

// ListWatchedRoots returns all registered watched directories.
func (d *DB) ListWatchedRoots(ctx context.Context) ([]WatchedRoot, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT id, path, is_network, poll_interval_s, enabled, auto_rename, created_at
		FROM watched_roots
		ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var roots []WatchedRoot
	for rows.Next() {
		var r WatchedRoot
		var netInt, enInt, autoInt int
		if err := rows.Scan(&r.ID, &r.Path, &netInt, &r.PollIntervalS, &enInt, &autoInt, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.IsNetwork = netInt != 0
		r.Enabled = enInt != 0
		r.AutoRename = autoInt != 0
		roots = append(roots, r)
	}
	return roots, rows.Err()
}

// SetRootAutoRename enables or disables automatic renaming for a specific watched root.
func (d *DB) SetRootAutoRename(ctx context.Context, rootID int64, enabled bool) error {
	flag := 0
	if enabled {
		flag = 1
	}
	_, err := d.sqlDB.ExecContext(ctx, `UPDATE watched_roots SET auto_rename = ? WHERE id = ?`, flag, rootID)
	return err
}

// IsRootAutoRenameEnabled reports whether a specific watched root has auto_rename enabled.
func (d *DB) IsRootAutoRenameEnabled(ctx context.Context, rootID int64) bool {
	var flag int
	err := d.sqlDB.QueryRowContext(ctx, `SELECT auto_rename FROM watched_roots WHERE id = ? AND enabled = 1`, rootID).Scan(&flag)
	return err == nil && flag != 0
}

// GetWatchedRootPath returns the root directory path for a watched_roots ID.
func (d *DB) GetWatchedRootPath(ctx context.Context, rootID int64) string {
	var p string
	_ = d.sqlDB.QueryRowContext(ctx, `SELECT path FROM watched_roots WHERE id = ?`, rootID).Scan(&p)
	return p
}

// GetFileByID fetches file metadata by primary key.
func (d *DB) GetFileByID(ctx context.Context, fileID int64) (*FileRecord, error) {
	row := d.sqlDB.QueryRowContext(ctx, `
		SELECT id, root_id, path, filename, ext, mime_type, size_bytes, mtime_ns,
		       content_hash, status, ocr_used, page_count, COALESCE(error_message, ''),
		       COALESCE(indexed_at, 0), updated_at
		FROM files WHERE id = ?`, fileID)

	var rec FileRecord
	var ocrInt int
	err := row.Scan(
		&rec.ID, &rec.RootID, &rec.Path, &rec.Filename, &rec.Ext, &rec.MimeType,
		&rec.SizeBytes, &rec.MtimeNS, &rec.ContentHash, &rec.Status, &ocrInt,
		&rec.PageCount, &rec.ErrorMessage, &rec.IndexedAt, &rec.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.OCRUsed = ocrInt != 0
	return &rec, nil
}

// MarkFileMissing marks a deleted/moved-away file as missing while retaining chunks & vectors
// so a subsequent move event with the same BLAKE3 hash can relink without re-embedding.
func (d *DB) MarkFileMissing(ctx context.Context, path string) (int64, error) {
	res, err := d.sqlDB.ExecContext(ctx, `
		UPDATE files SET status = 'missing', updated_at = ?
		WHERE path = ? AND status != 'missing'`, time.Now().Unix(), path)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// FindMissingByHash finds a previously indexed file marked missing that shares the exact BLAKE3 hash.
func (d *DB) FindMissingByHash(ctx context.Context, contentHash string) (*FileRecord, error) {
	row := d.sqlDB.QueryRowContext(ctx, `
		SELECT id, root_id, path, filename, ext, mime_type, size_bytes, mtime_ns,
		       content_hash, status, ocr_used, page_count, COALESCE(error_message, ''),
		       COALESCE(indexed_at, 0), updated_at
		FROM files
		WHERE content_hash = ? AND status = 'missing'
		ORDER BY updated_at DESC
		LIMIT 1`, contentHash)

	var rec FileRecord
	var ocrInt int
	err := row.Scan(
		&rec.ID, &rec.RootID, &rec.Path, &rec.Filename, &rec.Ext, &rec.MimeType,
		&rec.SizeBytes, &rec.MtimeNS, &rec.ContentHash, &rec.Status, &ocrInt,
		&rec.PageCount, &rec.ErrorMessage, &rec.IndexedAt, &rec.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.OCRUsed = ocrInt != 0
	return &rec, nil
}

// MoveFileRecord atomically updates a file's path, filename, ext, mtime, and chunk filenames
// (which triggers FTS5 update) without re-parsing or re-embedding.
func (d *DB) MoveFileRecord(ctx context.Context, fileID int64, newPath, newFilename, newExt string, mtimeNS int64) error {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	now := time.Now().Unix()
	if _, err = tx.ExecContext(ctx, `
		UPDATE files
		SET path = ?, filename = ?, ext = ?, mtime_ns = ?, status = 'indexed', updated_at = ?
		WHERE id = ?`, newPath, newFilename, newExt, mtimeNS, now, fileID); err != nil {
		return fmt.Errorf("update moved file: %w", err)
	}

	if _, err = tx.ExecContext(ctx, `UPDATE chunks SET filename = ? WHERE file_id = ?`, newFilename, fileID); err != nil {
		return fmt.Errorf("update moved chunk filenames: %w", err)
	}

	return tx.Commit()
}

// GetFileFirstChunk returns the first chunk's text for heuristic title/date extraction.
func (d *DB) GetFileFirstChunk(ctx context.Context, fileID int64) (string, error) {
	var content string
	err := d.sqlDB.QueryRowContext(ctx, `
		SELECT content FROM chunks WHERE file_id = ? ORDER BY chunk_index ASC LIMIT 1`, fileID).Scan(&content)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return content, err
}

// GetFileTopCollection returns the highest-scoring virtual collection name for a file.
func (d *DB) GetFileTopCollection(ctx context.Context, fileID int64) (string, float64, error) {
	var name string
	var score float64
	err := d.sqlDB.QueryRowContext(ctx, `
		SELECT vc.name, cf.score
		FROM collection_files cf
		JOIN virtual_collections vc ON vc.id = cf.collection_id
		WHERE cf.file_id = ?
		ORDER BY cf.score DESC
		LIMIT 1`, fileID).Scan(&name, &score)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	return name, score, err
}

// FindExactDuplicatesByHash returns IDs of other indexed files with the same BLAKE3 content hash.
func (d *DB) FindExactDuplicatesByHash(ctx context.Context, fileID int64, contentHash string) ([]int64, error) {
	if contentHash == "" {
		return nil, nil
	}
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT id FROM files
		WHERE content_hash = ? AND id != ? AND status = 'indexed'`, contentHash, fileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FindSemanticNearDuplicates queries vec_files KNN and returns other indexed files with cosine >= minSim.
func (d *DB) FindSemanticNearDuplicates(ctx context.Context, fileID int64, fileVecBlob []byte, minSim float64) (map[int64]float64, error) {
	if len(fileVecBlob) == 0 {
		return nil, nil
	}
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT v.file_id, v.distance
		FROM vec_files v
		JOIN files f ON f.id = v.file_id
		WHERE v.embedding MATCH ?
		  AND k = 15
		  AND f.status = 'indexed'
		ORDER BY v.distance ASC`, fileVecBlob)
	if err != nil {
		return nil, fmt.Errorf("vec_files knn: %w", err)
	}
	defer rows.Close()

	out := make(map[int64]float64)
	for rows.Next() {
		var otherID int64
		var dist float64
		if err := rows.Scan(&otherID, &dist); err != nil {
			return nil, err
		}
		if otherID == fileID {
			continue
		}
		sim := 1.0 - dist
		if sim >= minSim {
			out[otherID] = sim
		}
	}
	return out, rows.Err()
}

// UpsertDuplicatePair stores a duplicate pair with canonical ordering (file_id_a < file_id_b).
func (d *DB) UpsertDuplicatePair(ctx context.Context, id1, id2 int64, matchType string, similarity float64) error {
	if id1 == id2 {
		return nil
	}
	a, b := id1, id2
	if a > b {
		a, b = b, a
	}
	_, err := d.sqlDB.ExecContext(ctx, `
		INSERT INTO duplicate_pairs (file_id_a, file_id_b, match_type, similarity, dismissed, detected_at)
		VALUES (?, ?, ?, ?, 0, ?)
		ON CONFLICT(file_id_a, file_id_b) DO UPDATE SET
			match_type  = CASE WHEN excluded.match_type = 'exact_hash' THEN 'exact_hash' ELSE duplicate_pairs.match_type END,
			similarity  = MAX(duplicate_pairs.similarity, excluded.similarity),
			detected_at = excluded.detected_at`,
		a, b, matchType, similarity, time.Now().Unix())
	return err
}

// ListDuplicatePairs returns detected duplicate pairs joined with file paths.
func (d *DB) ListDuplicatePairs(ctx context.Context, includeDismissed bool) ([]DuplicatePairRecord, error) {
	whereClause := "WHERE dp.dismissed = 0 AND fa.status = 'indexed' AND fb.status = 'indexed'"
	if includeDismissed {
		whereClause = "WHERE fa.status = 'indexed' AND fb.status = 'indexed'"
	}

	q := fmt.Sprintf(`
		SELECT dp.file_id_a, fa.path, fa.filename,
		       dp.file_id_b, fb.path, fb.filename,
		       dp.match_type, dp.similarity, dp.dismissed, dp.detected_at
		FROM duplicate_pairs dp
		JOIN files fa ON fa.id = dp.file_id_a
		JOIN files fb ON fb.id = dp.file_id_b
		%s
		ORDER BY dp.similarity DESC, dp.detected_at DESC`, whereClause)

	rows, err := d.sqlDB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []DuplicatePairRecord
	for rows.Next() {
		var r DuplicatePairRecord
		var dismissedInt int
		if err := rows.Scan(
			&r.FileIDA, &r.PathA, &r.FilenameA,
			&r.FileIDB, &r.PathB, &r.FilenameB,
			&r.MatchType, &r.Similarity, &dismissedInt, &r.DetectedAt,
		); err != nil {
			return nil, err
		}
		r.Dismissed = dismissedInt != 0
		list = append(list, r)
	}
	return list, rows.Err()
}

// InsertRenameHistory records an applied rename for one-click undo.
func (d *DB) InsertRenameHistory(ctx context.Context, fileID int64, oldPath, newPath, suggestedBy string) (int64, error) {
	res, err := d.sqlDB.ExecContext(ctx, `
		INSERT INTO rename_history (file_id, old_path, new_path, suggested_by, status, applied_at)
		VALUES (?, ?, ?, ?, 'applied', ?)`,
		fileID, oldPath, newPath, suggestedBy, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// GetRenameHistoryByID fetches a rename history entry by ID.
func (d *DB) GetRenameHistoryByID(ctx context.Context, historyID int64) (*RenameHistoryRecord, error) {
	row := d.sqlDB.QueryRowContext(ctx, `
		SELECT id, file_id, old_path, new_path, suggested_by, status, applied_at, COALESCE(reverted_at, 0)
		FROM rename_history WHERE id = ?`, historyID)

	var r RenameHistoryRecord
	err := row.Scan(&r.ID, &r.FileID, &r.OldPath, &r.NewPath, &r.SuggestedBy, &r.Status, &r.AppliedAt, &r.RevertedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// MarkRenameReverted marks a rename history record as reverted.
func (d *DB) MarkRenameReverted(ctx context.Context, historyID int64) error {
	_, err := d.sqlDB.ExecContext(ctx, `
		UPDATE rename_history SET status = 'reverted', reverted_at = ? WHERE id = ?`,
		time.Now().Unix(), historyID)
	return err
}

// ListRenameHistory returns recent rename operations ordered newest first.
func (d *DB) ListRenameHistory(ctx context.Context, limit int) ([]RenameHistoryRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT id, file_id, old_path, new_path, suggested_by, status, applied_at, COALESCE(reverted_at, 0)
		FROM rename_history
		ORDER BY applied_at DESC, id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []RenameHistoryRecord
	for rows.Next() {
		var r RenameHistoryRecord
		if err := rows.Scan(&r.ID, &r.FileID, &r.OldPath, &r.NewPath, &r.SuggestedBy, &r.Status, &r.AppliedAt, &r.RevertedAt); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// CreateVirtualCollection creates a custom semantic_rule collection.
func (d *DB) CreateVirtualCollection(ctx context.Context, name, seedQuery string, threshold float64) (*VirtualCollection, error) {
	if threshold <= 0 || threshold > 1.0 {
		threshold = 0.85
	}
	res, err := d.sqlDB.ExecContext(ctx, `
		INSERT INTO virtual_collections (name, kind, seed_query, threshold, created_at)
		VALUES (?, 'semantic_rule', ?, ?, ?)`,
		name, seedQuery, threshold, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &VirtualCollection{
		ID:        id,
		Name:      name,
		Kind:      "semantic_rule",
		SeedQuery: seedQuery,
		Threshold: threshold,
	}, nil
}

// DeleteVirtualCollection removes a virtual collection and its collection_files links
// without touching any indexed file records or files on disk.
func (d *DB) DeleteVirtualCollection(ctx context.Context, collectionID int64) error {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, `DELETE FROM collection_files WHERE collection_id = ?`, collectionID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM virtual_collections WHERE id = ?`, collectionID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListAllFileVectors returns file_id -> embedding blob for all indexed files in vec_files.
func (d *DB) ListAllFileVectors(ctx context.Context) (map[int64][]byte, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT v.file_id, v.embedding
		FROM vec_files v
		JOIN files f ON f.id = v.file_id
		WHERE f.status = 'indexed'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[int64][]byte)
	for rows.Next() {
		var id int64
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			return nil, err
		}
		copied := make([]byte, len(blob))
		copy(copied, blob)
		out[id] = copied
	}
	return out, rows.Err()
}

// DismissDuplicatePair marks a duplicate pair as dismissed so it is hidden from active review.
func (d *DB) DismissDuplicatePair(ctx context.Context, id1, id2 int64) error {
	a, b := id1, id2
	if a > b {
		a, b = b, a
	}
	_, err := d.sqlDB.ExecContext(ctx, `
		UPDATE duplicate_pairs SET dismissed = 1 WHERE file_id_a = ? AND file_id_b = ?`, a, b)
	return err
}

// DeleteFileRecord removes a file and its chunks/vectors from SQLite.
func (d *DB) DeleteFileRecord(ctx context.Context, fileID int64) error {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, `DELETE FROM vec_chunks WHERE chunk_id IN (SELECT id FROM chunks WHERE file_id = ?)`, fileID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM vec_files WHERE file_id = ?`, fileID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM files WHERE id = ?`, fileID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteWatchedRoot removes a watched root and cascades its files/chunks/vectors.
func (d *DB) DeleteWatchedRoot(ctx context.Context, rootID int64) error {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, `DELETE FROM vec_chunks WHERE chunk_id IN (SELECT c.id FROM chunks c JOIN files f ON f.id = c.file_id WHERE f.root_id = ?)`, rootID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM vec_files WHERE file_id IN (SELECT id FROM files WHERE root_id = ?)`, rootID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM watched_roots WHERE id = ?`, rootID); err != nil {
		return err
	}
	return tx.Commit()
}

// GetCollectionsForFile returns virtual collection names assigned to a file.
func (d *DB) GetCollectionsForFile(ctx context.Context, fileID int64) ([]string, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT vc.name
		FROM collection_files cf
		JOIN virtual_collections vc ON vc.id = cf.collection_id
		WHERE cf.file_id = ?
		ORDER BY cf.score DESC`, fileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

// IsFileInCollection checks whether fileID belongs to collectionID.
func (d *DB) IsFileInCollection(ctx context.Context, fileID, collectionID int64) bool {
	var c int
	_ = d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM collection_files WHERE file_id = ? AND collection_id = ?`, fileID, collectionID).Scan(&c)
	return c > 0
}

// IsAutoRenameEnabled returns whether automatic renaming in watched roots is active.
func (d *DB) IsAutoRenameEnabled(ctx context.Context) bool {
	v, err := d.GetSetting(ctx, "auto_rename_enabled")
	return err == nil && v == "true"
}

// HasAppliedRenameHistory reports whether fileID already has an active applied rename entry.
func (d *DB) HasAppliedRenameHistory(ctx context.Context, fileID int64) (bool, error) {
	var count int
	err := d.sqlDB.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM rename_history
		WHERE file_id = ? AND status = 'applied'`, fileID).Scan(&count)
	return count > 0, err
}

// ListIndexedFilesInWatchedRoots returns all indexed files belonging to enabled watched_roots.
func (d *DB) ListIndexedFilesInWatchedRoots(ctx context.Context) ([]FileRecord, error) {
	return d.queryIndexedFiles(ctx, `
		SELECT f.id, f.root_id, f.path, f.filename, f.ext, f.mime_type, f.size_bytes, f.mtime_ns,
		       f.content_hash, f.status, f.ocr_used, f.page_count, COALESCE(f.error_message, ''),
		       COALESCE(f.indexed_at, 0), f.updated_at
		FROM files f
		JOIN watched_roots wr ON wr.id = f.root_id
		WHERE f.status = 'indexed' AND wr.enabled = 1
		ORDER BY f.id ASC`)
}

// ListIndexedFilesForAutoRename returns indexed files ONLY in watched_roots explicitly opted in (auto_rename = 1).
func (d *DB) ListIndexedFilesForAutoRename(ctx context.Context, rootID int64) ([]FileRecord, error) {
	if rootID > 0 {
		return d.queryIndexedFiles(ctx, `
			SELECT f.id, f.root_id, f.path, f.filename, f.ext, f.mime_type, f.size_bytes, f.mtime_ns,
			       f.content_hash, f.status, f.ocr_used, f.page_count, COALESCE(f.error_message, ''),
			       COALESCE(f.indexed_at, 0), f.updated_at
			FROM files f
			JOIN watched_roots wr ON wr.id = f.root_id
			WHERE f.status = 'indexed' AND wr.enabled = 1 AND wr.auto_rename = 1 AND f.root_id = ?
			ORDER BY f.id ASC`, rootID)
	}
	return d.queryIndexedFiles(ctx, `
		SELECT f.id, f.root_id, f.path, f.filename, f.ext, f.mime_type, f.size_bytes, f.mtime_ns,
		       f.content_hash, f.status, f.ocr_used, f.page_count, COALESCE(f.error_message, ''),
		       COALESCE(f.indexed_at, 0), f.updated_at
		FROM files f
		JOIN watched_roots wr ON wr.id = f.root_id
		WHERE f.status = 'indexed' AND wr.enabled = 1 AND wr.auto_rename = 1
		ORDER BY f.id ASC`)
}

// ListAllFiles returns all file records regardless of status (for diagnostics/reporting).
func (d *DB) ListAllFiles(ctx context.Context) ([]FileRecord, error) {
	return d.queryIndexedFiles(ctx, `
		SELECT id, root_id, path, filename, ext, mime_type, size_bytes, mtime_ns,
		       content_hash, status, ocr_used, page_count, COALESCE(error_message, ''),
		       COALESCE(indexed_at, 0), updated_at
		FROM files
		ORDER BY id ASC`)
}

func (d *DB) queryIndexedFiles(ctx context.Context, q string, args ...any) ([]FileRecord, error) {
	rows, err := d.sqlDB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []FileRecord
	for rows.Next() {
		var rec FileRecord
		var ocrInt int
		if err := rows.Scan(
			&rec.ID, &rec.RootID, &rec.Path, &rec.Filename, &rec.Ext, &rec.MimeType,
			&rec.SizeBytes, &rec.MtimeNS, &rec.ContentHash, &rec.Status, &ocrInt,
			&rec.PageCount, &rec.ErrorMessage, &rec.IndexedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, err
		}
		rec.OCRUsed = ocrInt != 0
		list = append(list, rec)
	}
	return list, rows.Err()
}

// ListAppliedAutoRenames returns all active auto_heuristic renames in reverse chronological order.
func (d *DB) ListAppliedAutoRenames(ctx context.Context) ([]RenameHistoryRecord, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT id, file_id, old_path, new_path, suggested_by, status, applied_at, COALESCE(reverted_at, 0)
		FROM rename_history
		WHERE status = 'applied' AND suggested_by = 'auto_heuristic'
		ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []RenameHistoryRecord
	for rows.Next() {
		var r RenameHistoryRecord
		if err := rows.Scan(&r.ID, &r.FileID, &r.OldPath, &r.NewPath, &r.SuggestedBy, &r.Status, &r.AppliedAt, &r.RevertedAt); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}
