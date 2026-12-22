package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/ai/llm"
	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/intelligence"
	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/pipeline"
	"github.com/kadir/semantic-file-os/core/internal/storage"
	"github.com/kadir/semantic-file-os/core/internal/watcher"
)

// EventBroker fans out live indexing/daemon events to connected SSE clients.
type EventBroker struct {
	mu      sync.RWMutex
	clients map[chan pipeline.Event]struct{}
}

func NewEventBroker() *EventBroker {
	return &EventBroker{
		clients: make(map[chan pipeline.Event]struct{}),
	}
}

func (b *EventBroker) Publish(ev pipeline.Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.clients {
		select {
		case ch <- ev:
		default:
			// Drop if slow client buffer is full
		}
	}
}

func (b *EventBroker) Subscribe() chan pipeline.Event {
	ch := make(chan pipeline.Event, 64)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *EventBroker) Unsubscribe(ch chan pipeline.Event) {
	b.mu.Lock()
	delete(b.clients, ch)
	b.mu.Unlock()
	close(ch)
}

// Server exposes the token-protected local HTTP + SSE API for Tauri v2 and CLI clients.
type Server struct {
	mu           sync.RWMutex
	db           *storage.DB
	embedder     *onnx.Embedder
	ocr          parser.OCRProvider
	watcher      *watcher.Watcher
	broker       *EventBroker
	token        string
	modelsReady  bool
	modelsStatus string
	mux          *http.ServeMux
}

func New(db *storage.DB, embedder *onnx.Embedder, ocr parser.OCRProvider, w *watcher.Watcher, broker *EventBroker, token string) *Server {
	s := &Server{
		db:           db,
		embedder:     embedder,
		ocr:          ocr,
		watcher:      w,
		broker:       broker,
		token:        token,
		modelsReady:  embedder != nil,
		modelsStatus: "Hazır",
		mux:          http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) SetEngines(embedder *onnx.Embedder, ocr parser.OCRProvider, w *watcher.Watcher, ready bool, status string) {
	s.mu.Lock()
	s.embedder = embedder
	s.ocr = ocr
	if w != nil {
		s.watcher = w
	}
	s.modelsReady = ready
	s.modelsStatus = status
	s.mu.Unlock()
}

func (s *Server) getEngines() (*onnx.Embedder, parser.OCRProvider, *watcher.Watcher) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.embedder, s.ocr, s.watcher
}

func (s *Server) Handler() http.Handler {
	return s.corsMiddleware(s.authMiddleware(s.mux))
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/api/v1/health", s.handleHealth)
	s.mux.HandleFunc("/api/v1/stats", s.handleStats)
	s.mux.HandleFunc("/api/v1/search", s.handleSearch)
	s.mux.HandleFunc("/api/v1/collections", s.handleCollections)
	s.mux.HandleFunc("/api/v1/collections/delete", s.handleCollectionDelete)
	s.mux.HandleFunc("/api/v1/duplicates", s.handleDuplicates)
	s.mux.HandleFunc("/api/v1/duplicates/dismiss", s.handleDuplicateDismiss)
	s.mux.HandleFunc("/api/v1/files/delete", s.handleFileDelete)
	s.mux.HandleFunc("/api/v1/rename/suggest", s.handleRenameSuggest)
	s.mux.HandleFunc("/api/v1/rename/apply", s.handleRenameApply)
	s.mux.HandleFunc("/api/v1/rename/revert", s.handleRenameRevert)
	s.mux.HandleFunc("/api/v1/rename/revert-all", s.handleRenameRevertAll)
	s.mux.HandleFunc("/api/v1/rename/history", s.handleRenameHistory)
	s.mux.HandleFunc("/api/v1/roots", s.handleRoots)
	s.mux.HandleFunc("/api/v1/roots/delete", s.handleRootDelete)
	s.mux.HandleFunc("/api/v1/roots/auto-rename", s.handleRootAutoRename)
	s.mux.HandleFunc("/api/v1/settings", s.handleGeneralSettings)
	s.mux.HandleFunc("/api/v1/settings/llm", s.handleLLMSettings)
	s.mux.HandleFunc("/api/v1/ai/ollama/models", s.handleOllamaModels)
	s.mux.HandleFunc("/api/v1/ai/summarize", s.handleAISummarize)
	s.mux.HandleFunc("/api/v1/ai/compare", s.handleAICompare)
	s.mux.HandleFunc("/api/v1/events", s.handleSSE)
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && (strings.HasPrefix(origin, "http://localhost") ||
			strings.HasPrefix(origin, "http://127.0.0.1") ||
			strings.HasPrefix(origin, "tauri://") ||
			strings.HasPrefix(origin, "https://tauri.localhost")) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-SFOS-Token")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			next.ServeHTTP(w, r)
			return
		}
		got := r.Header.Get("X-SFOS-Token")
		if got == "" && r.URL.Path == "/api/v1/events" {
			// Browser EventSource cannot set custom headers; allow query token on SSE only.
			got = r.URL.Query().Get("token")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized: invalid X-SFOS-Token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	embReady := s.embedder != nil
	ocrReady := s.ocr != nil
	mReady := s.modelsReady
	mStatus := s.modelsStatus
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"embedder_ready": embReady,
		"ocr_ready":      ocrReady,
		"models_ready":   mReady,
		"models_status":  mStatus,
	})
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.db.GetStats(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	vecVer, _ := s.db.VecVersion(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"db_path":          s.db.Path(),
		"sqlite_vec":       vecVer,
		"root_count":       stats.RootCount,
		"file_count":       stats.FileCount,
		"indexed_count":    stats.IndexedCount,
		"failed_count":     stats.FailedCount,
		"chunk_count":      stats.ChunkCount,
		"vec_chunk_count":  stats.VecChunkCount,
		"vec_file_count":   stats.VecFileCount,
		"collection_count": stats.CollectionCount,
		"total_bytes":      stats.TotalBytes,
	})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing query parameter 'q'"})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = "hybrid"
	}
	limit := 15
	if lStr := r.URL.Query().Get("limit"); lStr != "" {
		if n, err := strconv.Atoi(lStr); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}

	var (
		results  []storage.SearchResult
		queryVec []byte
		err      error
	)

	embedder, _, _ := s.getEngines()
	start := time.Now()
	if (mode == "hybrid" || mode == "vector") && embedder != nil {
		vec, embErr := embedder.EmbedQuery(query)
		if embErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": embErr.Error()})
			return
		}
		queryVec = onnx.SerializeFloat32(vec)
	} else if mode == "hybrid" && embedder == nil {
		mode = "fts"
	}

	switch mode {
	case "fts":
		results, err = s.db.SearchFTS(r.Context(), query, limit)
	case "vector":
		results, err = s.db.SearchVector(r.Context(), queryVec, limit)
	case "hybrid":
		results, err = s.db.SearchHybridRRF(r.Context(), query, queryVec, limit)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid mode"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	type enrichedResult struct {
		storage.SearchResult
		Collections []string `json:"collections"`
	}

	var collectionFilter int64
	if cidStr := r.URL.Query().Get("collection_id"); cidStr != "" {
		if cid, perr := strconv.ParseInt(cidStr, 10, 64); perr == nil && cid > 0 {
			collectionFilter = cid
		}
	}

	enriched := make([]enrichedResult, 0, len(results))
	for _, res := range results {
		if collectionFilter > 0 && !s.db.IsFileInCollection(r.Context(), res.FileID, collectionFilter) {
			continue
		}
		cols, _ := s.db.GetCollectionsForFile(r.Context(), res.FileID)
		if cols == nil {
			cols = []string{}
		}
		enriched = append(enriched, enrichedResult{
			SearchResult: res,
			Collections:  cols,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"query":      query,
		"mode":       mode,
		"elapsed_ms": float64(time.Since(start).Microseconds()) / 1000.0,
		"count":      len(enriched),
		"results":    enriched,
	})
}

func (s *Server) handleCollections(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			Name      string  `json:"name"`
			SeedQuery string  `json:"seed_query"`
			Threshold float64 `json:"threshold"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.SeedQuery) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name and seed_query required"})
			return
		}
		col, err := s.db.CreateVirtualCollection(r.Context(), strings.TrimSpace(req.Name), strings.TrimSpace(req.SeedQuery), req.Threshold)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		// Embed seed_query and classify existing indexed files against all collections
		embedder, _, _ := s.getEngines()
		if embedder != nil {
			if centroids, cerr := intelligence.SyncCollectionCentroids(r.Context(), s.db, embedder); cerr == nil {
				if vecMap, verr := s.db.ListAllFileVectors(r.Context()); verr == nil {
					for fid, blob := range vecMap {
						_, _ = intelligence.ClassifyFile(r.Context(), s.db, fid, onnx.DeserializeFloat32(blob), centroids, 2)
					}
				}
			}
		}
		s.broker.Publish(pipeline.Event{
			Type:    "collection_created",
			Payload: map[string]any{"id": col.ID, "name": col.Name},
		})
		writeJSON(w, http.StatusCreated, col)
		return
	}

	includeFiles := r.URL.Query().Get("files") == "true" || r.URL.Query().Get("files") == "1"
	cols, err := s.db.ListCollections(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	type colResp struct {
		ID        int64                        `json:"id"`
		Name      string                       `json:"name"`
		Kind      string                       `json:"kind"`
		SeedQuery string                       `json:"seed_query"`
		Threshold float64                      `json:"threshold"`
		FileCount int                          `json:"file_count"`
		Files     []storage.CollectionFileItem `json:"files,omitempty"`
	}

	out := make([]colResp, 0, len(cols))
	for _, c := range cols {
		item := colResp{
			ID:        c.ID,
			Name:      c.Name,
			Kind:      c.Kind,
			SeedQuery: c.SeedQuery,
			Threshold: c.Threshold,
			FileCount: c.FileCount,
		}
		if includeFiles && c.FileCount > 0 {
			if files, ferr := s.db.ListCollectionFiles(r.Context(), c.ID, 50); ferr == nil {
				item.Files = files
			}
		}
		out = append(out, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{"collections": out})
}

func (s *Server) handleCollectionDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST or DELETE required"})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid collection id required"})
		return
	}
	if err := s.db.DeleteVirtualCollection(r.Context(), req.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.broker.Publish(pipeline.Event{
		Type:    "collection_deleted",
		Payload: map[string]any{"id": req.ID},
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "id": req.ID})
}

func (s *Server) handleDuplicates(w http.ResponseWriter, r *http.Request) {
	dups, err := s.db.ListDuplicatePairs(r.Context(), false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if dups == nil {
		dups = []storage.DuplicatePairRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":      len(dups),
		"duplicates": dups,
	})
}

func (s *Server) handleDuplicateDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		FileIDA int64 `json:"file_id_a"`
		FileIDB int64 `json:"file_id_b"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileIDA <= 0 || req.FileIDB <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "file_id_a and file_id_b required"})
		return
	}
	if err := s.db.DismissDuplicatePair(r.Context(), req.FileIDA, req.FileIDB); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "dismissed"})
}

func (s *Server) handleFileDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		FileID int64 `json:"file_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid file_id required"})
		return
	}
	rec, err := s.db.GetFileByID(r.Context(), req.FileID)
	if err != nil || rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
		return
	}
	if err := os.Remove(rec.Path); err != nil && !os.IsNotExist(err) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": fmt.Sprintf("delete file on disk: %v", err)})
		return
	}
	if err := s.db.DeleteFileRecord(r.Context(), rec.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.broker.Publish(pipeline.Event{
		Type:    "file_deleted",
		Payload: map[string]any{"file_id": rec.ID, "path": rec.Path, "filename": rec.Filename},
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "file_id": rec.ID})
}

func (s *Server) handleRenameHistory(w http.ResponseWriter, r *http.Request) {
	list, err := s.db.ListRenameHistory(r.Context(), 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if list == nil {
		list = []storage.RenameHistoryRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": list})
}

func (s *Server) handleRootDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid root id required"})
		return
	}
	if err := s.db.DeleteWatchedRoot(r.Context(), req.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "id": req.ID})
}

func (s *Server) handleRootAutoRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		ID         int64 `json:"id"`
		AutoRename bool  `json:"auto_rename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid root id required"})
		return
	}
	wasEnabled := s.db.IsRootAutoRenameEnabled(r.Context(), req.ID)
	if err := s.db.SetRootAutoRename(r.Context(), req.ID, req.AutoRename); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if req.AutoRename && !wasEnabled && s.db.IsAutoRenameEnabled(r.Context()) {
		go func(rid int64) {
			renamed, skipped, _ := intelligence.AutoRenameRootIndexed(context.Background(), s.db, rid, func(hist *storage.RenameHistoryRecord) {
				s.broker.Publish(pipeline.Event{
					Type: "rename_applied",
					Payload: map[string]any{
						"history_id":   hist.ID,
						"file_id":      hist.FileID,
						"old_path":     hist.OldPath,
						"new_path":     hist.NewPath,
						"suggested_by": hist.SuggestedBy,
					},
				})
			})
			s.broker.Publish(pipeline.Event{
				Type: "auto_rename_completed",
				Payload: map[string]any{
					"renamed_count": renamed,
					"skipped_count": skipped,
				},
			})
		}(req.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": req.ID, "auto_rename": req.AutoRename})
}

func (s *Server) handleRenameSuggest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		FileID int64  `json:"file_id"`
		Mode   string `json:"mode"`
		Lang   string `json:"lang"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid file_id required"})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(req.Mode))
	}

	sug, err := intelligence.SuggestRename(r.Context(), s.db, req.FileID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	if mode == "llm" {
		cfg, _ := llm.LoadConfig(r.Context(), s.db)
		prov, perr := llm.NewProvider(cfg)
		if perr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": perr.Error()})
			return
		}
		fullText, _ := s.db.GetFileFullText(r.Context(), req.FileID, 3000)
		lang := strings.ToLower(strings.TrimSpace(req.Lang))
		var sysPrompt, userPrompt string
		if lang == "en" {
			sysPrompt = "You are a file naming assistant. Return ONLY a single-line ASCII filename without spaces, using underscores (format: YYYY-MM-DD_Category_ShortTitle" + filepath.Ext(sug.CurrentFilename) + "). Do not include any explanation."
			userPrompt = fmt.Sprintf("Current filename: %s\nEstimated category: %s\nEstimated date: %s\n\nContent excerpt:\n%s",
				sug.CurrentFilename, sug.CategoryLabel, sug.ExtractedDate, fullText)
		} else {
			sysPrompt = "Sen bir dosya adlandirma asistanisin. Yalnizca tek satirlik, ASCII karakterli, bosluksuz, alt cizgili bir dosya adi dondur (format: YYYY-MM-DD_Kategori_KisaBaslik" + filepath.Ext(sug.CurrentFilename) + "). Baska hicbir aciklama yazma."
			userPrompt = fmt.Sprintf("Mevcut dosya adi: %s\nTahmini kategori: %s\nTahmini tarih: %s\n\nIcerik ozeti:\n%s",
				sug.CurrentFilename, sug.CategoryLabel, sug.ExtractedDate, fullText)
		}
		rawName, cerr := prov.Chat(r.Context(), sysPrompt, userPrompt)
		if cerr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": cerr.Error()})
			return
		}
		cleaned := sanitizeLLMFilename(rawName, filepath.Ext(sug.CurrentFilename))
		if cleaned != "" {
			sug.SuggestedFilename = cleaned
			sug.SuggestedPath = filepath.Join(filepath.Dir(sug.CurrentPath), cleaned)
			sug.SuggestedBy = prov.Name()
		}
	}

	writeJSON(w, http.StatusOK, sug)
}

func sanitizeLLMFilename(raw, fallbackExt string) string {
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(raw), "\n")[0])
	line = strings.Trim(line, "`\"' ")
	line = filepath.Base(line)
	replacer := strings.NewReplacer(" ", "_", "/", "_", "\\", "_", ":", "_", "*", "", "?", "", "<", "", ">", "", "|", "")
	line = replacer.Replace(line)
	if line == "" || line == "." || line == ".." {
		return ""
	}
	if filepath.Ext(line) == "" && fallbackExt != "" {
		line += fallbackExt
	}
	return line
}

func (s *Server) handleRenameApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		FileID      int64  `json:"file_id"`
		NewFilename string `json:"new_filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID <= 0 || strings.TrimSpace(req.NewFilename) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "file_id and new_filename required"})
		return
	}
	hist, err := intelligence.ApplyRename(r.Context(), s.db, req.FileID, req.NewFilename, "heuristic")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.broker.Publish(pipeline.Event{
		Type: "rename_applied",
		Payload: map[string]any{
			"history_id": hist.ID,
			"file_id":    hist.FileID,
			"old_path":   hist.OldPath,
			"new_path":   hist.NewPath,
		},
	})
	writeJSON(w, http.StatusOK, hist)
}

func (s *Server) handleRenameRevert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		HistoryID int64 `json:"history_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.HistoryID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid history_id required"})
		return
	}
	hist, err := intelligence.RevertRename(r.Context(), s.db, req.HistoryID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.broker.Publish(pipeline.Event{
		Type: "rename_reverted",
		Payload: map[string]any{
			"history_id": hist.ID,
			"file_id":    hist.FileID,
			"restored":   hist.OldPath,
		},
	})
	writeJSON(w, http.StatusOK, hist)
}

func (s *Server) handleRenameRevertAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	reverted, failed, errs, err := intelligence.RevertAllAutoRenames(r.Context(), s.db)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if errs == nil {
		errs = []string{}
	}
	s.broker.Publish(pipeline.Event{
		Type: "rename_reverted",
		Payload: map[string]any{
			"bulk":           true,
			"reverted_count": reverted,
			"failed_count":   failed,
		},
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"reverted_count": reverted,
		"failed_count":   failed,
		"errors":         errs,
	})
}

func (s *Server) handleGeneralSettings(w http.ResponseWriter, r *http.Request) {
	getLang := func(ctx context.Context) string {
		if v, err := s.db.GetSetting(ctx, "ui_language"); err == nil && (v == "en" || v == "tr") {
			return v
		}
		return "tr"
	}

	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"auto_rename_enabled": s.db.IsAutoRenameEnabled(r.Context()),
			"language":            getLang(r.Context()),
		})

	case http.MethodPost:
		var req struct {
			AutoRenameEnabled *bool   `json:"auto_rename_enabled"`
			Language          *string `json:"language"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
			return
		}
		if req.Language != nil {
			lang := strings.ToLower(strings.TrimSpace(*req.Language))
			if lang == "en" || lang == "tr" {
				if err := s.db.SetSetting(r.Context(), "ui_language", lang); err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
					return
				}
			}
		}
		wasEnabled := s.db.IsAutoRenameEnabled(r.Context())
		if req.AutoRenameEnabled != nil {
			val := "false"
			if *req.AutoRenameEnabled {
				val = "true"
			}
			if err := s.db.SetSetting(r.Context(), "auto_rename_enabled", val); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			// When toggled ON, trigger background bulk auto-rename across existing indexed files
			if *req.AutoRenameEnabled && !wasEnabled {
				go func() {
					renamed, skipped, _ := intelligence.AutoRenameAllIndexed(context.Background(), s.db, func(hist *storage.RenameHistoryRecord) {
						s.broker.Publish(pipeline.Event{
							Type: "rename_applied",
							Payload: map[string]any{
								"history_id":   hist.ID,
								"file_id":      hist.FileID,
								"old_path":     hist.OldPath,
								"new_path":     hist.NewPath,
								"suggested_by": hist.SuggestedBy,
							},
						})
					})
					s.broker.Publish(pipeline.Event{
						Type: "auto_rename_completed",
						Payload: map[string]any{
							"renamed_count": renamed,
							"skipped_count": skipped,
						},
					})
				}()
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"auto_rename_enabled": s.db.IsAutoRenameEnabled(r.Context()),
			"language":            getLang(r.Context()),
		})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET or POST required"})
	}
}

func (s *Server) handleRoots(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		roots, err := s.db.ListWatchedRoots(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"roots": roots})

	case http.MethodPost:
		var req struct {
			Path      string `json:"path"`
			IsNetwork bool   `json:"is_network"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "path required"})
			return
		}
		cleanPath := strings.TrimSpace(req.Path)
		// Only UNC paths (\\server\share) are network shares; local drive paths (e.g. OneDrive Desktop) are local.
		isNet := req.IsNetwork && strings.HasPrefix(cleanPath, `\\`)
		if strings.HasPrefix(cleanPath, `\\`) && !strings.HasPrefix(cleanPath, `\\?\`) {
			isNet = true
		}
		rootID, err := s.db.EnsureWatchedRoot(r.Context(), cleanPath, isNet)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		root := storage.WatchedRoot{
			ID:            rootID,
			Path:          cleanPath,
			IsNetwork:     isNet,
			PollIntervalS: 300,
			Enabled:       true,
		}
		embedder, ocr, wInst := s.getEngines()
		if wInst != nil {
			_ = wInst.AddRoot(context.Background(), root)
		}

		// Trigger async initial scan
		go func() {
			_, _ = pipeline.IndexDirectory(context.Background(), s.db, req.Path, pipeline.IndexOptions{
				Embedder: embedder,
				OCR:      ocr,
				OnEvent:  s.broker.Publish,
			})
		}()

		writeJSON(w, http.StatusCreated, root)

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET or POST required"})
	}
}

func (s *Server) handleLLMSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := llm.LoadConfig(r.Context(), s.db)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		hasKey := cfg.OpenAIAPIKey != ""
		if hasKey {
			cfg.OpenAIAPIKey = "••••••••"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"config":      cfg,
			"has_api_key": hasKey,
		})

	case http.MethodPost:
		var cfg llm.Config
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
			return
		}
		if err := llm.SaveConfig(r.Context(), s.db, cfg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "saved"})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET or POST required"})
	}
}

func (s *Server) handleOllamaModels(w http.ResponseWriter, r *http.Request) {
	url := strings.TrimSpace(r.URL.Query().Get("url"))
	if url == "" {
		if cfg, err := llm.LoadConfig(r.Context(), s.db); err == nil {
			url = cfg.OllamaURL
		}
	}
	models, err := llm.ListOllamaModels(r.Context(), url)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "models": []string{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) handleAISummarize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		FileID int64  `json:"file_id"`
		Lang   string `json:"lang"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid file_id required"})
		return
	}

	cfg, err := llm.LoadConfig(r.Context(), s.db)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	prov, err := llm.NewProvider(cfg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	rec, err := s.db.GetFileByID(r.Context(), req.FileID)
	if err != nil || rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "dosya bulunamadi"})
		return
	}
	text, err := s.db.GetFileFullText(r.Context(), req.FileID, 12000)
	if err != nil || text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "belgede ozetlenecek metin bulunamadi"})
		return
	}

	lang := strings.ToLower(strings.TrimSpace(req.Lang))
	var sysPrompt, userPrompt string
	if lang == "en" {
		sysPrompt = "You are a professional document analyst. Summarize the document concisely in structured English Markdown: 1) Overview, 2) Key Details (Dates, Amounts, Parties), 3) Notable Clauses or Action Items."
		userPrompt = fmt.Sprintf("File: %s\n\nContent:\n%s", rec.Filename, text)
	} else {
		sysPrompt = "Sen profesyonel bir belge analiz asistanisin. Verilen belgeyi Turkce olarak kisa, net ve yapilandirilmis Markdown formatinda ozetle: 1) Genel Ozet, 2) Kritik Bilgiler (Tarihler, Tutarlar, Taraflar), 3) Dikkat Edilmesi Gereken Maddeler."
		userPrompt = fmt.Sprintf("Dosya: %s\n\nIcerik:\n%s", rec.Filename, text)
	}

	md, err := prov.Chat(r.Context(), sysPrompt, userPrompt)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"file_id":  rec.ID,
		"filename": rec.Filename,
		"provider": prov.Name(),
		"model":    prov.Model(),
		"markdown": md,
	})
}

func (s *Server) handleAICompare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		FileIDs []int64 `json:"file_ids"`
		Lang    string  `json:"lang"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.FileIDs) < 2 || len(req.FileIDs) > 5 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "karsilastirma icin 2 ile 5 arasinda belge secmelisiniz"})
		return
	}

	cfg, err := llm.LoadConfig(r.Context(), s.db)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	prov, err := llm.NewProvider(cfg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	perFileBudget := 14000 / len(req.FileIDs)
	var docBlocks strings.Builder
	var filenames []string

	for idx, fid := range req.FileIDs {
		rec, rerr := s.db.GetFileByID(r.Context(), fid)
		if rerr != nil || rec == nil {
			continue
		}
		text, _ := s.db.GetFileFullText(r.Context(), fid, perFileBudget)
		filenames = append(filenames, rec.Filename)
		docBlocks.WriteString(fmt.Sprintf("=== DOC %d: %s ===\n%s\n\n", idx+1, rec.Filename, text))
	}
	if len(filenames) < 2 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "en az 2 gecerli belge bulunamadi"})
		return
	}

	sysPrompt := "Sen profesyonel bir belge karsilastirma uzmanisin. Verilen belgeleri Turkce Markdown formatinda karsilastir: 1) Ortak Noktalar, 2) Temel Farklar (Tutar, Tarih, Kosullar, Maddeler), 3) Ozet Karsilastirma Tablosu."
	if strings.ToLower(strings.TrimSpace(req.Lang)) == "en" {
		sysPrompt = "You are a professional document comparison specialist. Compare the provided documents in structured English Markdown: 1) Common Points, 2) Key Differences (Amounts, Dates, Terms, Clauses), 3) Summary Comparison Table."
	}
	md, err := prov.Chat(r.Context(), sysPrompt, docBlocks.String())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"files":    filenames,
		"provider": prov.Name(),
		"model":    prov.Model(),
		"markdown": md,
	})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "streaming unsupported"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.broker.Subscribe()
	defer s.broker.Unsubscribe(ch)

	fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"ready\"}\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			data, _ := json.Marshal(ev.Payload)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
