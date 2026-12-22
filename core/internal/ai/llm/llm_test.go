package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/kadir/semantic-file-os/core/internal/storage"
)

func TestOllamaAndOpenAIProvidersAndSettings(t *testing.T) {
	ctx := context.Background()

	// Mock Ollama server
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]string{{"name": "llama3.2:latest"}, {"name": "qwen2.5:7b"}},
			})
		case "/api/chat":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]string{"content": "## Ozet\n- Test maddesi"},
			})
		}
	}))
	defer ollamaSrv.Close()

	models, err := ListOllamaModels(ctx, ollamaSrv.URL)
	if err != nil || len(models) != 2 {
		t.Fatalf("expected 2 ollama models, got %v (err=%v)", models, err)
	}

	p, err := NewProvider(Config{Provider: "ollama", OllamaURL: ollamaSrv.URL, OllamaModel: "llama3.2:latest"})
	if err != nil {
		t.Fatalf("NewProvider ollama: %v", err)
	}
	out, err := p.Chat(ctx, "sys", "user")
	if err != nil || out != "## Ozet\n- Test maddesi" {
		t.Fatalf("unexpected ollama chat output: %q (err=%v)", out, err)
	}

	// Mock OpenAI-compatible server
	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "2026-12-22_Fatura_Acme.pdf"}},
			},
		})
	}))
	defer oaSrv.Close()

	// Verify SQLite settings roundtrip
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "llm.db"))
	if err != nil {
		t.Fatalf("Open DB: %v", err)
	}
	defer db.Close()

	if err := SaveConfig(ctx, db, Config{
		Provider:      "openai",
		OpenAIBaseURL: oaSrv.URL,
		OpenAIAPIKey:  "sk-test",
		OpenAIModel:   "gpt-4o-mini",
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	loaded, err := LoadConfig(ctx, db)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	oaProv, err := NewProvider(loaded)
	if err != nil {
		t.Fatalf("NewProvider openai: %v", err)
	}
	oaOut, err := oaProv.Chat(ctx, "sys", "user")
	if err != nil || oaOut != "2026-12-22_Fatura_Acme.pdf" {
		t.Fatalf("unexpected openai output: %q (err=%v)", oaOut, err)
	}
}
