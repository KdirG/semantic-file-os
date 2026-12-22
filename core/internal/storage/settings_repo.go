package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// GetSetting reads a setting value by key, returning "" if not found.
func (d *DB) GetSetting(ctx context.Context, key string) (string, error) {
	var val string
	err := d.sqlDB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// SetSetting upserts a key/value setting.
func (d *DB) SetSetting(ctx context.Context, key, value string) error {
	_, err := d.sqlDB.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value      = excluded.value,
			updated_at = excluded.updated_at`,
		key, value, time.Now().Unix())
	return err
}

// GetAllSettings returns all key/value pairs stored in settings.
func (d *DB) GetAllSettings(ctx context.Context) (map[string]string, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// GetFileFullText concatenates a file's chunks up to maxRunes for LLM summarization/comparison.
func (d *DB) GetFileFullText(ctx context.Context, fileID int64, maxRunes int) (string, error) {
	if maxRunes <= 0 {
		maxRunes = 12000
	}
	rows, err := d.sqlDB.QueryContext(ctx, `
		SELECT content FROM chunks WHERE file_id = ? ORDER BY chunk_index ASC`, fileID)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	var b strings.Builder
	runeCount := 0
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return "", err
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
			runeCount += 2
		}
		r := []rune(c)
		if runeCount+len(r) > maxRunes {
			rem := maxRunes - runeCount
			if rem > 0 {
				b.WriteString(string(r[:rem]))
			}
			break
		}
		b.WriteString(c)
		runeCount += len(r)
	}
	return strings.TrimSpace(b.String()), rows.Err()
}
