package storage

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigrationsSeedAndFTSSearch(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")

	db, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	// Verify sqlite-vec is loaded
	vecVer, err := db.VecVersion(ctx)
	if err != nil || vecVer == "" {
		t.Fatalf("expected sqlite-vec version, got %q (err=%v)", vecVer, err)
	}

	// Verify default virtual_collections seed data
	cols, err := db.ListCollections(ctx)
	if err != nil {
		t.Fatalf("ListCollections failed: %v", err)
	}
	if len(cols) < 8 {
		t.Fatalf("expected at least 8 seeded virtual_collections, got %d", len(cols))
	}

	// Verify upsert + FTS5 trigger + Turkish diacritic-insensitive search
	rootID, err := db.EnsureWatchedRoot(ctx, `C:\Belgeler`, false)
	if err != nil {
		t.Fatalf("EnsureWatchedRoot failed: %v", err)
	}

	rec := &FileRecord{
		RootID:      rootID,
		Path:        `C:\Belgeler\kira_2026.txt`,
		Filename:    "kira_2026.txt",
		Ext:         ".txt",
		MimeType:    "text/plain",
		SizeBytes:   256,
		MtimeNS:     1000,
		ContentHash: "abc123",
		Status:      "indexed",
		PageCount:   1,
	}
	chunks := []ChunkInput{
		{
			ChunkIndex: 0,
			PageNum:    1,
			CharStart:  0,
			CharEnd:    120,
			Content:    "Bu kira sözleşmesi kapsamında kiracı iki aylık depozito bedelini peşin ödeyecektir.",
		},
	}

	if _, err := db.UpsertFileWithChunks(ctx, rec, chunks); err != nil {
		t.Fatalf("UpsertFileWithChunks failed: %v", err)
	}

	// Search without Turkish diacritics should still match via remove_diacritics 2
	results, err := db.SearchFTS(ctx, "sozlesmesi depozito", 5)
	if err != nil {
		t.Fatalf("SearchFTS failed: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 search result, got %d", len(results))
	}
	if results[0].Filename != "kira_2026.txt" {
		t.Fatalf("unexpected filename: %s", results[0].Filename)
	}
}
