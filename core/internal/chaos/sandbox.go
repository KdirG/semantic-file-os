package chaos

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const sandboxPrefix = "sfos-chaos-"

// Sandbox represents a strictly isolated temporary run directory created by sfos-chaos-gen.
type Sandbox struct {
	RootDir     string // <os.TempDir()>\sfos-chaos-<ts>-<rand>
	CorpusDir   string // <RootDir>\corpus
	DBPath      string // <RootDir>\chaos.db
	ReportDir   string // <RootDir>\reports
	createdByMe bool
}

// ValidateNoExternalTarget rejects any user-supplied directory argument that points outside
// os.TempDir() or could touch real user data.
func ValidateNoExternalTarget(userArg string) error {
	if strings.TrimSpace(userArg) == "" {
		return nil
	}
	return fmt.Errorf("guvenlik reddi: harici hedef dizin (%q) kabul edilmez; sfos-chaos-gen yalnizca sistem gecici klasorunde (%s) kendi olusturdugu alt klasorde calisir", userArg, os.TempDir())
}

// CreateSandbox creates a brand-new isolated directory strictly inside os.TempDir().
func CreateSandbox() (*Sandbox, error) {
	tempBase, err := filepath.Abs(os.TempDir())
	if err != nil {
		return nil, fmt.Errorf("resolve temp dir: %w", err)
	}
	tempBase = filepath.Clean(tempBase)

	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s%s-%s", sandboxPrefix, time.Now().Format("20060102-150405"), hex.EncodeToString(rnd[:]))
	rootDir := filepath.Join(tempBase, name)

	// Double-check parent is strictly os.TempDir()
	if !strings.EqualFold(filepath.Clean(filepath.Dir(rootDir)), tempBase) {
		return nil, fmt.Errorf("guvenlik reddi: sandbox %q sistem gecici dizini disinda", rootDir)
	}

	corpusDir := filepath.Join(rootDir, "corpus")
	reportDir := filepath.Join(rootDir, "reports")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		return nil, fmt.Errorf("create sandbox corpus: %w", err)
	}
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return nil, fmt.Errorf("create sandbox reports: %w", err)
	}

	return &Sandbox{
		RootDir:     rootDir,
		CorpusDir:   corpusDir,
		DBPath:      filepath.Join(rootDir, "chaos.db"),
		ReportDir:   reportDir,
		createdByMe: true,
	}, nil
}

// SafeCleanup removes ONLY the sandbox directory created by this Sandbox instance.
// It uses Lstat + reparse-point checks so symlinks and Windows NTFS junctions are NEVER followed.
func (s *Sandbox) SafeCleanup() error {
	if s == nil || !s.createdByMe || s.RootDir == "" {
		return fmt.Errorf("guvenlik reddi: yalnizca aracin kendi olusturdugu sandbox silinebilir")
	}

	tempBase, err := filepath.Abs(os.TempDir())
	if err != nil {
		return err
	}
	cleanRoot := filepath.Clean(s.RootDir)
	if !strings.EqualFold(filepath.Clean(filepath.Dir(cleanRoot)), filepath.Clean(tempBase)) ||
		!strings.HasPrefix(filepath.Base(cleanRoot), sandboxPrefix) {
		return fmt.Errorf("guvenlik reddi: %q gecerli bir sfos-chaos sandbox yolu degil", cleanRoot)
	}

	return safeRemoveTreeNoFollow(cleanRoot)
}

// safeRemoveTreeNoFollow recursively deletes a directory tree without ever traversing
// into symlinks or Windows NTFS junctions (only unlinks the link entry itself).
func safeRemoveTreeNoFollow(path string) error {
	// Support Windows >260 char paths during cleanup
	accessPath := toLongPath(path)

	info, err := os.Lstat(accessPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}

	// Never recurse into symlinks or Windows junctions/reparse points: unlink the link itself only!
	if isLinkOrReparsePoint(accessPath, info) {
		return os.Remove(accessPath)
	}

	if !info.IsDir() {
		_ = os.Chmod(accessPath, 0o666)
		return os.Remove(accessPath)
	}

	entries, err := os.ReadDir(accessPath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		if rerr := safeRemoveTreeNoFollow(child); rerr != nil {
			return rerr
		}
	}

	_ = os.Chmod(accessPath, 0o777)
	return os.Remove(accessPath)
}

// IsInsideSandbox verifies that targetPath is strictly inside s.RootDir.
func (s *Sandbox) IsInsideSandbox(targetPath string) bool {
	if s == nil || s.RootDir == "" {
		return false
	}
	absTarget, err := filepath.Abs(strings.TrimPrefix(targetPath, `\\?\`))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(s.RootDir, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
