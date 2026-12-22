package llm

import (
	"context"
	"fmt"
	"strings"

	"github.com/kadir/semantic-file-os/core/internal/storage"
)

// Provider abstracts optional Pro LLM backends (local Ollama or BYOK OpenAI-compatible APIs).
type Provider interface {
	Name() string
	Model() string
	Chat(ctx context.Context, systemPrompt, userPrompt string) (string, error)
}

type Config struct {
	Provider      string `json:"provider"` // "none" | "ollama" | "openai"
	OllamaURL     string `json:"ollama_url"`
	OllamaModel   string `json:"ollama_model"`
	OpenAIBaseURL string `json:"openai_base_url"`
	OpenAIAPIKey  string `json:"openai_api_key"`
	OpenAIModel   string `json:"openai_model"`
}

func DefaultConfig() Config {
	return Config{
		Provider:      "none",
		OllamaURL:     "http://127.0.0.1:11434",
		OllamaModel:   "llama3.2",
		OpenAIBaseURL: "https://api.openai.com/v1",
		OpenAIModel:   "gpt-4o-mini",
	}
}

// LoadConfig reads LLM settings from the local SQLite settings table.
func LoadConfig(ctx context.Context, db *storage.DB) (Config, error) {
	cfg := DefaultConfig()
	all, err := db.GetAllSettings(ctx)
	if err != nil {
		return cfg, err
	}
	if v := strings.TrimSpace(all["llm.provider"]); v != "" {
		cfg.Provider = v
	}
	if v := strings.TrimSpace(all["llm.ollama_url"]); v != "" {
		cfg.OllamaURL = v
	}
	if v := strings.TrimSpace(all["llm.ollama_model"]); v != "" {
		cfg.OllamaModel = v
	}
	if v := strings.TrimSpace(all["llm.openai_base_url"]); v != "" {
		cfg.OpenAIBaseURL = v
	}
	if v := strings.TrimSpace(all["llm.openai_api_key"]); v != "" {
		cfg.OpenAIAPIKey = v
	}
	if v := strings.TrimSpace(all["llm.openai_model"]); v != "" {
		cfg.OpenAIModel = v
	}
	return cfg, nil
}

// SaveConfig persists LLM settings to the local SQLite settings table.
func SaveConfig(ctx context.Context, db *storage.DB, cfg Config) error {
	pairs := map[string]string{
		"llm.provider":        strings.ToLower(strings.TrimSpace(cfg.Provider)),
		"llm.ollama_url":      strings.TrimRight(strings.TrimSpace(cfg.OllamaURL), "/"),
		"llm.ollama_model":    strings.TrimSpace(cfg.OllamaModel),
		"llm.openai_base_url": strings.TrimRight(strings.TrimSpace(cfg.OpenAIBaseURL), "/"),
		"llm.openai_model":    strings.TrimSpace(cfg.OpenAIModel),
	}
	// Only overwrite API key if explicitly provided (allows UI to submit masked/empty key)
	if key := strings.TrimSpace(cfg.OpenAIAPIKey); key != "" && !strings.HasPrefix(key, "••••") {
		pairs["llm.openai_api_key"] = key
	}
	for k, v := range pairs {
		if err := db.SetSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}

// NewProvider constructs the configured LLM provider.
func NewProvider(cfg Config) (Provider, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "", "none":
		return nil, fmt.Errorf("LLM saglayicisi etkin degil (Ayarlar -> Pro AI bolumunden Ollama veya BYOK yapilandirin)")
	case "ollama":
		if cfg.OllamaURL == "" {
			cfg.OllamaURL = "http://127.0.0.1:11434"
		}
		if cfg.OllamaModel == "" {
			return nil, fmt.Errorf("Ollama modeli secilmedi")
		}
		return &OllamaProvider{BaseURL: strings.TrimRight(cfg.OllamaURL, "/"), ModelName: cfg.OllamaModel}, nil
	case "openai":
		if cfg.OpenAIBaseURL == "" {
			cfg.OpenAIBaseURL = "https://api.openai.com/v1"
		}
		if cfg.OpenAIAPIKey == "" {
			return nil, fmt.Errorf("OpenAI-uyumlu API anahtari eksik")
		}
		if cfg.OpenAIModel == "" {
			cfg.OpenAIModel = "gpt-4o-mini"
		}
		return &OpenAIProvider{
			BaseURL:   strings.TrimRight(cfg.OpenAIBaseURL, "/"),
			APIKey:    cfg.OpenAIAPIKey,
			ModelName: cfg.OpenAIModel,
		}, nil
	default:
		return nil, fmt.Errorf("bilinmeyen LLM saglayicisi: %s", cfg.Provider)
	}
}
