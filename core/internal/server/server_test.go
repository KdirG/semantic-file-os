package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/storage"
)

func TestHTTPAPIAuthRenameAndSSE(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(tmpDir, "srv.db"))
	if err != nil {
		t.Fatalf("Open DB: %v", err)
	}
	defer db.Close()

	rootID, _ := db.EnsureWatchedRoot(ctx, tmpDir, false)
	samplePath := filepath.Join(tmpDir, "doc1.txt")
	_ = os.WriteFile(samplePath, []byte("2026-12-22 Kira sozlesmesi depozito maddesi"), 0o644)
	fileID, err := db.UpsertFileWithChunks(ctx, &storage.FileRecord{
		RootID: rootID, Path: samplePath, Filename: "doc1.txt", Ext: ".txt",
		SizeBytes: 42, MtimeNS: 1000, ContentHash: "h1", Status: "indexed", PageCount: 1,
	}, []storage.ChunkInput{{ChunkIndex: 0, PageNum: 1, Content: "2026-12-22 Kira sozlesmesi depozito maddesi"}})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	const secret = "test-session-token-123"
	broker := NewEventBroker()
	srv := New(db, nil, nil, nil, broker, secret)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. /health is public
	resp, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %v (err=%v)", resp, err)
	}
	_ = resp.Body.Close()

	// 2. /stats without X-SFOS-Token returns 401
	resp, err = http.Get(ts.URL + "/api/v1/stats")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d (err=%v)", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// 3. /search with token works
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/search?q=depozito&mode=fts", nil)
	req.Header.Set("X-SFOS-Token", secret)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /search, got %v (err=%v)", resp, err)
	}
	var searchBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&searchBody)
	_ = resp.Body.Close()
	if int(searchBody["count"].(float64)) != 1 {
		t.Fatalf("expected 1 search result, got %v", searchBody)
	}

	// 4. SSE /events stream receives connected + live rename_applied event
	sseCtx, cancelSSE := context.WithTimeout(ctx, 3*time.Second)
	defer cancelSSE()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/events?token="+secret, nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /events, got %v (err=%v)", sseResp, err)
	}
	defer sseResp.Body.Close()

	// Trigger rename/suggest -> rename/apply -> rename/revert via API
	sugReqBody, _ := json.Marshal(map[string]any{"file_id": fileID})
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/rename/suggest", bytes.NewReader(sugReqBody))
	req.Header.Set("X-SFOS-Token", secret)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rename/suggest failed: %v", err)
	}
	var sugResp struct {
		SuggestedFilename string `json:"suggested_filename"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&sugResp)
	_ = resp.Body.Close()
	if sugResp.SuggestedFilename == "" {
		t.Fatalf("empty suggested_filename")
	}

	applyBody, _ := json.Marshal(map[string]any{"file_id": fileID, "new_filename": sugResp.SuggestedFilename})
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/rename/apply", bytes.NewReader(applyBody))
	req.Header.Set("X-SFOS-Token", secret)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rename/apply failed: %v", err)
	}
	var histResp struct {
		ID int64 `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&histResp)
	_ = resp.Body.Close()

	// Verify SSE delivered "event: rename_applied"
	sc := bufio.NewScanner(sseResp.Body)
	sawRenameEvent := false
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, "event: rename_applied") {
			sawRenameEvent = true
			break
		}
	}
	if !sawRenameEvent {
		t.Fatalf("expected SSE to emit event: rename_applied")
	}

	// Revert via API
	revBody, _ := json.Marshal(map[string]any{"history_id": histResp.ID})
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/rename/revert", bytes.NewReader(revBody))
	req.Header.Set("X-SFOS-Token", secret)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rename/revert failed: %v", err)
	}
	_ = resp.Body.Close()
}
