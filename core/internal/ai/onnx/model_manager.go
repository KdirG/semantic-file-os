package onnx

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ProgressCallback reports live download progress for first-run model setup.
type ProgressCallback func(item string, downloaded, total int64)

var (
	progressMu sync.RWMutex
	progressCb ProgressCallback
)

// SetProgressCallback registers a global download progress callback (e.g. SSE broadcaster).
func SetProgressCallback(cb ProgressCallback) {
	progressMu.Lock()
	progressCb = cb
	progressMu.Unlock()
}

func reportProgress(item string, downloaded, total int64) {
	progressMu.RLock()
	cb := progressCb
	progressMu.RUnlock()
	if cb != nil {
		cb(item, downloaded, total)
	}
}

const (
	DefaultModelID      = "multilingual-e5-small-int8"
	DefaultModelURL     = "https://huggingface.co/Xenova/multilingual-e5-small/resolve/main/onnx/model_quantized.onnx"
	DefaultTokenizerURL = "https://huggingface.co/Xenova/multilingual-e5-small/resolve/main/tokenizer.json"
	DefaultORTVersion   = "1.23.1"
	EmbeddingDim        = 384
)

type ModelAssets struct {
	ModelPath     string
	TokenizerPath string
	ORTLibPath    string
	ORTCacheDir   string
}

// DefaultModelsDir returns the local cache directory for ONNX models and runtime libraries.
func DefaultModelsDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "SemanticFileOS", "models")
	}
	return filepath.Join(".", ".sfos", "models")
}

// EnsureDefaultModel verifies that multilingual-e5-small (INT8 ONNX), its tokenizer.json,
// and the native ONNX Runtime shared library exist locally, downloading them atomically on first run.
func EnsureDefaultModel(ctx context.Context, baseDir string, logFn func(string)) (*ModelAssets, error) {
	if baseDir == "" {
		baseDir = DefaultModelsDir()
	}
	modelDir := filepath.Join(baseDir, DefaultModelID)
	ortCacheDir := filepath.Join(baseDir, "ort-runtime", DefaultORTVersion)
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		return nil, fmt.Errorf("create model dir: %w", err)
	}
	if err := os.MkdirAll(ortCacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create ort cache dir: %w", err)
	}

	modelPath := filepath.Join(modelDir, "model_quantized.onnx")
	tokenizerPath := filepath.Join(modelDir, "tokenizer.json")

	if err := ensureFile(ctx, tokenizerPath, DefaultTokenizerURL, "tokenizer.json", logFn); err != nil {
		return nil, err
	}
	if err := ensureFile(ctx, modelPath, DefaultModelURL, "model_quantized.onnx (~115 MB)", logFn); err != nil {
		return nil, err
	}

	var ortLibPath string
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		var err error
		ortLibPath, err = ensureWindowsORTDLL(ctx, ortCacheDir, logFn)
		if err != nil {
			return nil, err
		}
	}

	return &ModelAssets{
		ModelPath:     modelPath,
		TokenizerPath: tokenizerPath,
		ORTLibPath:    ortLibPath,
		ORTCacheDir:   ortCacheDir,
	}, nil
}

func ensureWindowsORTDLL(ctx context.Context, ortDir string, logFn func(string)) (string, error) {
	// 1. Prefer bundled onnxruntime.dll right next to the running executable (Tauri sidecar bundle)
	if exePath, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exePath)
		for _, candidate := range []string{
			filepath.Join(exeDir, "onnxruntime.dll"),
			filepath.Join(exeDir, "resources", "onnxruntime.dll"),
		} {
			if info, serr := os.Stat(candidate); serr == nil && info.Size() > 1024*1024 {
				return candidate, nil
			}
		}
	}

	// 2. Check local cache directory
	dllPath := filepath.Join(ortDir, "onnxruntime.dll")
	if info, err := os.Stat(dllPath); err == nil && info.Size() > 1024*1024 {
		return dllPath, nil
	}

	zipURL := fmt.Sprintf("https://github.com/microsoft/onnxruntime/releases/download/v%s/onnxruntime-win-x64-%s.zip", DefaultORTVersion, DefaultORTVersion)
	zipPath := filepath.Join(ortDir, fmt.Sprintf("onnxruntime-win-x64-%s.zip", DefaultORTVersion))
	if err := ensureFile(ctx, zipPath, zipURL, fmt.Sprintf("onnxruntime-win-x64-%s.zip", DefaultORTVersion), logFn); err != nil {
		return "", err
	}
	defer os.Remove(zipPath)

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("open ort zip: %w", err)
	}
	defer zr.Close()

	// Extract onnxruntime.dll and providers_shared.dll if present
	extracted := false
	for _, f := range zr.File {
		base := strings.ToLower(filepath.Base(f.Name))
		if base != "onnxruntime.dll" && base != "onnxruntime_providers_shared.dll" {
			continue
		}
		dest := filepath.Join(ortDir, filepath.Base(f.Name))
		rc, err := f.Open()
		if err != nil {
			return "", fmt.Errorf("open zip entry %s: %w", f.Name, err)
		}
		out, err := os.Create(dest)
		if err != nil {
			_ = rc.Close()
			return "", fmt.Errorf("create %s: %w", dest, err)
		}
		_, copyErr := io.Copy(out, rc)
		_ = rc.Close()
		closeErr := out.Close()
		if copyErr != nil {
			return "", fmt.Errorf("extract %s: %w", f.Name, copyErr)
		}
		if closeErr != nil {
			return "", fmt.Errorf("close %s: %w", dest, closeErr)
		}
		if base == "onnxruntime.dll" {
			extracted = true
		}
	}

	if !extracted {
		return "", fmt.Errorf("onnxruntime.dll not found inside archive")
	}
	if logFn != nil {
		logFn(fmt.Sprintf("Hazir: %s", dllPath))
	}
	return dllPath, nil
}

func ensureFile(ctx context.Context, destPath, url, label string, logFn func(string)) error {
	if info, err := os.Stat(destPath); err == nil && info.Size() > 1024 {
		return nil
	}

	if logFn != nil {
		logFn(fmt.Sprintf("Indiriliyor: %s ...", label))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", label, err)
	}
	req.Header.Set("User-Agent", "SemanticFileOS/0.2")

	client := &http.Client{Timeout: 15 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", label, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", label, resp.StatusCode)
	}

	tmpPath := destPath + ".part"
	out, err := os.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmpPath, err)
	}

	totalBytes := resp.ContentLength
	reportProgress(label, 0, totalBytes)

	buf := make([]byte, 64*1024)
	var downloaded int64
	lastTick := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = out.Close()
				_ = os.Remove(tmpPath)
				return fmt.Errorf("write %s: %w", label, werr)
			}
			downloaded += int64(n)
			if time.Since(lastTick) >= 250*time.Millisecond {
				reportProgress(label, downloaded, totalBytes)
				lastTick = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = out.Close()
			_ = os.Remove(tmpPath)
			return fmt.Errorf("read %s: %w", label, rerr)
		}
	}
	reportProgress(label, downloaded, totalBytes)
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close %s: %w", label, err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("finalize %s: %w", label, err)
	}

	if logFn != nil {
		logFn(fmt.Sprintf("Hazir: %s", destPath))
	}
	return nil
}
