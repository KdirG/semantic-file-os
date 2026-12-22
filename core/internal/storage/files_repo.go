package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type FileRecord struct {
	ID           int64
	RootID       int64
	Path         string
	Filename     string
	Ext          string
	MimeType     string
	SizeBytes    int64
	MtimeNS      int64
	ContentHash  string
	Status       string
	OCRUsed      bool
	PageCount    int
	ErrorMessage string
	IndexedAt    int64
	UpdatedAt    int64
}

type ChunkInput struct {
	ChunkIndex int
	PageNum    int
	CharStart  int
	CharEnd    int
	Content    string
	Embedding  []byte // Optional serialized float32[384] for vec_chunks
}

type VirtualCollection struct {
	ID           int64
	Name         string
	Kind         string
	SeedQuery    string
	CentroidBlob []byte
	Threshold    float64
	FileCount    int
}

type CollectionMatch struct {
	CollectionID int64
	Score        float64
}

type CollectionFileItem struct {
	FileID   int64
	Filename string
	Path     string
	Score    float64
}

type IndexStats struct {
	RootCount       int
	FileCount       int
	IndexedCount    int
	FailedCount     int
	ChunkCount      int
	VecChunkCount   int
	VecFileCount    int
	CollectionCount int
	TotalBytes      int64
}

// EnsureWatchedRoot registers a root directory if not already present and returns its ID.
func (d *DB) EnsureWatchedRoot(ctx context.Context, rootPath string, isNetwork bool) (int64, error) {
	now := time.Now().Unix()
	netFlag := 0
	if isNetwork {
		netFlag = 1
	}

	_, err := d.sqlDB.ExecContext(ctx, `
		INSERT OR IGNORE INTO watched_roots (path, is_network, created_at)
		VALUES (?, ?, ?)`, rootPath, netFlag, now)
	if err != nil {
		return 0, fmt.Errorf("insert watched_root: %w", err)
	}

	var id int64
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT id FROM watched_roots WHERE path = ?`, rootPath).Scan(&id); err != nil {
		return 0, fmt.Errorf("select watched_root: %w", err)
	}
	return id, nil
}

// GetFileByPath fetches existing metadata for fast-path change detection.
func (d *DB) GetFileByPath(ctx context.Context, path string) (*FileRecord, error) {
	row := d.sqlDB.QueryRowContext(ctx, `
		SELECT id, root_id, path, filename, ext, mime_type, size_bytes, mtime_ns,
		       content_hash, status, ocr_used, page_count, COALESCE(error_message, ''),
		       COALESCE(indexed_at, 0), updated_at
		FROM files WHERE path = ?`, path)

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

// HasFileVector reports whether a file already has a document-level vector in vec_files.
func (d *DB) HasFileVector(ctx context.Context, fileID int64) (bool, error) {
	var count int
	err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM vec_files WHERE file_id = ?`, fileID).Scan(&count)
	return count > 0, err
}

// UpsertFileWithChunks atomically writes file metadata and chunks (without vectors).
func (d *DB) UpsertFileWithChunks(ctx context.Context, rec *FileRecord, chunks []ChunkInput) (int64, error) {
	return d.UpsertFileWithChunksAndVector(ctx, rec, chunks, nil)
}

// UpsertFileWithChunksAndVector atomically writes file metadata, chunks (updating FTS5 via triggers),
// chunk embeddings into vec_chunks, and the document centroid embedding into vec_files.
func (d *DB) UpsertFileWithChunksAndVector(ctx context.Context, rec *FileRecord, chunks []ChunkInput, fileVec []byte) (int64, error) {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	now := time.Now().Unix()
	ocrInt := 0
	if rec.OCRUsed {
		ocrInt = 1
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO files (
			root_id, path, filename, ext, mime_type, size_bytes, mtime_ns,
			content_hash, status, ocr_used, page_count, error_message, indexed_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			root_id       = excluded.root_id,
			filename      = excluded.filename,
			ext           = excluded.ext,
			mime_type     = excluded.mime_type,
			size_bytes    = excluded.size_bytes,
			mtime_ns      = excluded.mtime_ns,
			content_hash  = excluded.content_hash,
			status        = excluded.status,
			ocr_used      = excluded.ocr_used,
			page_count    = excluded.page_count,
			error_message = excluded.error_message,
			indexed_at    = excluded.indexed_at,
			updated_at    = excluded.updated_at
	`, rec.RootID, rec.Path, rec.Filename, rec.Ext, rec.MimeType, rec.SizeBytes, rec.MtimeNS,
		rec.ContentHash, rec.Status, ocrInt, rec.PageCount, nullString(rec.ErrorMessage), now, now)
	if err != nil {
		return 0, fmt.Errorf("upsert file: %w", err)
	}

	var fileID int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM files WHERE path = ?`, rec.Path).Scan(&fileID); err != nil {
		return 0, fmt.Errorf("fetch file id: %w", err)
	}

	// Clean old vector entries before deleting chunks
	if _, err = tx.ExecContext(ctx, `DELETE FROM vec_chunks WHERE chunk_id IN (SELECT id FROM chunks WHERE file_id = ?)`, fileID); err != nil {
		return 0, fmt.Errorf("delete old vec_chunks: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM vec_files WHERE file_id = ?`, fileID); err != nil {
		return 0, fmt.Errorf("delete old vec_files: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM chunks WHERE file_id = ?`, fileID); err != nil {
		return 0, fmt.Errorf("delete old chunks: %w", err)
	}

	if len(chunks) > 0 {
		chunkStmt, prepErr := tx.PrepareContext(ctx, `
			INSERT INTO chunks (file_id, chunk_index, page_num, char_start, char_end, filename, content)
			VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if prepErr != nil {
			err = prepErr
			return 0, fmt.Errorf("prepare chunk insert: %w", err)
		}
		defer chunkStmt.Close()

		vecStmt, prepErr := tx.PrepareContext(ctx, `
			INSERT INTO vec_chunks (chunk_id, embedding) VALUES (?, ?)`)
		if prepErr != nil {
			err = prepErr
			return 0, fmt.Errorf("prepare vec_chunks insert: %w", err)
		}
		defer vecStmt.Close()

		for _, c := range chunks {
			res, execErr := chunkStmt.ExecContext(ctx, fileID, c.ChunkIndex, c.PageNum, c.CharStart, c.CharEnd, rec.Filename, c.Content)
			if execErr != nil {
				err = execErr
				return 0, fmt.Errorf("insert chunk %d: %w", c.ChunkIndex, err)
			}
			if len(c.Embedding) > 0 {
				chunkID, idErr := res.LastInsertId()
				if idErr != nil {
					err = idErr
					return 0, fmt.Errorf("chunk last insert id: %w", err)
				}
				if _, err = vecStmt.ExecContext(ctx, chunkID, c.Embedding); err != nil {
					return 0, fmt.Errorf("insert vec_chunk %d: %w", chunkID, err)
				}
			}
		}
	}

	if len(fileVec) > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO vec_files (file_id, embedding) VALUES (?, ?)`, fileID, fileVec); err != nil {
			return 0, fmt.Errorf("insert vec_files: %w", err)
		}
	}

	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit upsert: %w", err)
	}
	return fileID, nil
}

// ListCollections returns all virtual collections along with their centroids and current file counts.
func (d *DB) ListCollections(ctx context.Context) ([]VirtualCollection, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT vc.id, vc.name, vc.kind, COALESCE(vc.seed_query, ''), vc.centroid_blob, vc.threshold,
		       COUNT(cf.file_id) AS file_count
		FROM virtual_collections vc
		LEFT JOIN collection_files cf ON cf.collection_id = vc.id
		GROUP BY vc.id
		ORDER BY vc.id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []VirtualCollection
	for rows.Next() {
		var vc VirtualCollection
		if err := rows.Scan(&vc.ID, &vc.Name, &vc.Kind, &vc.SeedQuery, &vc.CentroidBlob, &vc.Threshold, &vc.FileCount); err != nil {
			return nil, err
		}
		list = append(list, vc)
	}
	return list, rows.Err()
}

// UpdateCollectionCentroid stores the embedded centroid vector for a virtual collection.
func (d *DB) UpdateCollectionCentroid(ctx context.Context, collectionID int64, centroid []byte) error {
	_, err := d.sqlDB.ExecContext(ctx, `UPDATE virtual_collections SET centroid_blob = ? WHERE id = ?`, centroid, collectionID)
	return err
}

// ReplaceAutoFileCollections replaces auto-classified (is_manual = 0) collection memberships for a file.
func (d *DB) ReplaceAutoFileCollections(ctx context.Context, fileID int64, matches []CollectionMatch) error {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.ExecContext(ctx, `DELETE FROM collection_files WHERE file_id = ? AND is_manual = 0`, fileID); err != nil {
		return err
	}

	for _, m := range matches {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO collection_files (collection_id, file_id, score, is_manual)
			VALUES (?, ?, ?, 0)
			ON CONFLICT(collection_id, file_id) DO UPDATE SET
				score = excluded.score
			WHERE collection_files.is_manual = 0`, m.CollectionID, fileID, m.Score)
		if err != nil {
			return err
		}
	}

	return tx.Commit()
}

// ListCollectionFiles returns files belonging to a specific virtual collection ordered by similarity score.
func (d *DB) ListCollectionFiles(ctx context.Context, collectionID int64, limit int) ([]CollectionFileItem, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT f.id, f.filename, f.path, cf.score
		FROM collection_files cf
		JOIN files f ON f.id = cf.file_id
		WHERE cf.collection_id = ? AND f.status = 'indexed'
		ORDER BY cf.score DESC
		LIMIT ?`, collectionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []CollectionFileItem
	for rows.Next() {
		var it CollectionFileItem
		if err := rows.Scan(&it.FileID, &it.Filename, &it.Path, &it.Score); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// GetStats returns aggregate index metrics including vector counts.
func (d *DB) GetStats(ctx context.Context) (*IndexStats, error) {
	var s IndexStats
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM watched_roots`).Scan(&s.RootCount); err != nil {
		return nil, err
	}
	if err := d.sqlDB.QueryRowContext(ctx, `
		SELECT COUNT(1),
		       COALESCE(SUM(CASE WHEN status = 'indexed' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(size_bytes), 0)
		FROM files`).Scan(&s.FileCount, &s.IndexedCount, &s.FailedCount, &s.TotalBytes); err != nil {
		return nil, err
	}
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM chunks`).Scan(&s.ChunkCount); err != nil {
		return nil, err
	}
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM vec_chunks`).Scan(&s.VecChunkCount); err != nil {
		return nil, err
	}
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM vec_files`).Scan(&s.VecFileCount); err != nil {
		return nil, err
	}
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM virtual_collections`).Scan(&s.CollectionCount); err != nil {
		return nil, err
	}
	return &s, nil
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
