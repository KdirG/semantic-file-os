package chaos

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSandboxGuardsAndJunctionSafeCleanup(t *testing.T) {
	// 1. External target must be rejected
	if err := ValidateNoExternalTarget(`C:\KADIR`); err == nil {
		t.Fatalf("expected external user directory to be rejected")
	}
	if err := ValidateNoExternalTarget(""); err != nil {
		t.Fatalf("expected empty target arg to be allowed: %v", err)
	}

	// 2. Create sandbox strictly inside os.TempDir()
	sb, err := CreateSandbox()
	if err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}

	// 3. Create an external canary folder inside t.TempDir() and place an NTFS junction inside sandbox pointing to it!
	canaryDir := filepath.Join(t.TempDir(), "canary-must-survive")
	if err := os.MkdirAll(canaryDir, 0o755); err != nil {
		t.Fatalf("mkdir canary: %v", err)
	}
	canaryFile := filepath.Join(canaryDir, "precious.txt")
	if err := os.WriteFile(canaryFile, []byte("DO NOT DELETE"), 0o644); err != nil {
		t.Fatalf("write canary: %v", err)
	}

	linkInsideSandbox := filepath.Join(sb.CorpusDir, "evil-junction")
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/C", "mklink", "/J", linkInsideSandbox, canaryDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
		}
	} else {
		if err := os.Symlink(canaryDir, linkInsideSandbox); err != nil {
			t.Fatalf("symlink failed: %v", err)
		}
	}

	// 4. SafeCleanup must delete sandbox WITHOUT following the junction into canaryDir!
	if err := sb.SafeCleanup(); err != nil {
		t.Fatalf("SafeCleanup: %v", err)
	}

	if _, err := os.Stat(sb.RootDir); !os.IsNotExist(err) {
		t.Fatalf("expected sandbox %s to be removed", sb.RootDir)
	}
	if data, err := os.ReadFile(canaryFile); err != nil || string(data) != "DO NOT DELETE" {
		t.Fatalf("CRITICAL: junction target canary was modified or deleted! err=%v data=%q", err, string(data))
	}
}

func TestDeterministicSmallGenerator(t *testing.T) {
	sb, err := CreateSandbox()
	if err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	defer func() { _ = sb.SafeCleanup() }()

	m, err := GenerateCorpus(sb, ModeSmall, 42)
	if err != nil {
		t.Fatalf("GenerateCorpus: %v", err)
	}
	if m.TotalFiles < 280 || m.TotalFiles > 350 {
		t.Fatalf("expected ~300 files in small mode, got %d", m.TotalFiles)
	}
	if len(m.SearchQueries) != 30 {
		t.Fatalf("expected 30 Turkish queries, got %d", len(m.SearchQueries))
	}
	if len(m.LongPathFiles) == 0 || len(m.LongPathFiles[0]) <= 260 {
		t.Fatalf("expected >260 char path, got %v", m.LongPathFiles)
	}
	if _, err := os.Stat(filepath.Join(m.PlainCodeAppDir, "assets", "labels.txt")); err != nil {
		t.Fatalf("missing plain-code-app asset: %v", err)
	}
}
