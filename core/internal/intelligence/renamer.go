package intelligence

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/kadir/semantic-file-os/core/internal/storage"
)

var (
	reISODate          = regexp.MustCompile(`\b(20\d{2}|19\d{2})[-./](0[1-9]|1[0-2])[-./](0[1-9]|[12]\d|3[01])\b`)
	reTRDate           = regexp.MustCompile(`\b(0[1-9]|[12]\d|3[01])[-./](0[1-9]|1[0-2])[-./](20\d{2}|19\d{2})\b`)
	reAlreadyFormatted = regexp.MustCompile(`^(19|20)\d{2}-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])_`)
)

// autoRenameAllowedExts whitelists user document & media extensions safe for automatic renaming.
// Executables, libraries, source code, configs, and archives (.exe, .dll, .go, .js, .json, etc.) are strictly excluded.
var autoRenameAllowedExts = map[string]struct{}{
	".pdf":  {},
	".docx": {},
	".xlsx": {},
	".txt":  {},
	".md":   {},
	".png":  {},
	".jpg":  {},
	".jpeg": {},
	".webp": {},
}

var autoRenameBlockedDirs = map[string]struct{}{
	".git": {}, ".hg": {}, ".svn": {}, ".sfos": {}, "node_modules": {}, "__pycache__": {},
	"target": {}, "bin": {}, "obj": {}, "dist": {}, "build": {}, "vendor": {},
	"windows": {}, "program files": {}, "program files (x86)": {}, "programdata": {},
}

var autoRenameBlockedNames = map[string]struct{}{
	"readme.md": {}, "readme.txt": {}, "license.txt": {}, "license.md": {},
	"changelog.md": {}, "contributing.md": {}, "desktop.ini": {}, "thumbs.db": {},
}

var projectRootMarkers = map[string]struct{}{
	".git": {}, "package.json": {}, "go.mod": {}, "cargo.toml": {}, "pyproject.toml": {},
	"pom.xml": {}, "build.gradle": {}, "composer.json": {},
}

var sourceCodeExts = map[string]struct{}{
	".go": {}, ".py": {}, ".js": {}, ".ts": {}, ".jsx": {}, ".tsx": {},
	".rs": {}, ".c": {}, ".cpp": {}, ".cc": {}, ".h": {}, ".hpp": {},
	".cs": {}, ".java": {}, ".rb": {}, ".php": {}, ".swift": {}, ".kt": {},
	".svelte": {}, ".vue": {}, ".sln": {}, ".csproj": {},
}

var collectionLabelMap = map[string]string{
	"Faturalar":                "Fatura",
	"Sözleşmeler":              "Sozlesme",
	"Raporlar":                 "Rapor",
	"Projeler & Sunumlar":      "Proje",
	"Finans & Banka":           "Finans",
	"İK & Özgeçmişler":         "IK",
	"Resmi & Kimlik Belgeleri": "ResmiBelge",
	"Notlar & Araştırma":       "Not",
}

var stopWords = map[string]struct{}{
	"ve": {}, "ile": {}, "veya": {}, "icin": {}, "bu": {}, "bir": {}, "isbu": {},
	"olan": {}, "olarak": {}, "tarafindan": {}, "kapsaminda": {}, "uyarinca": {},
	"ait": {}, "the": {}, "and": {}, "for": {}, "with": {}, "from": {}, "that": {},
	"this": {}, "kdv": {}, "dahil": {}, "toplam": {}, "tl": {}, "try": {}, "usd": {},
}

type RenameSuggestion struct {
	FileID            int64  `json:"file_id"`
	CurrentPath       string `json:"current_path"`
	CurrentFilename   string `json:"current_filename"`
	SuggestedFilename string `json:"suggested_filename"`
	SuggestedPath     string `json:"suggested_path"`
	ExtractedDate     string `json:"extracted_date"`
	CategoryLabel     string `json:"category_label"`
	ExtractedTitle    string `json:"extracted_title"`
	SuggestedBy       string `json:"suggested_by"`
}

// SuggestRename generates a clean, heuristic filename suggestion without modifying any file on disk.
// Format: YYYY-MM-DD_Category_TitleOrEntity.ext (e.g. 2026-12-22_Fatura_KadikoyYazilim.pdf)
func SuggestRename(ctx context.Context, db *storage.DB, fileID int64) (*RenameSuggestion, error) {
	rec, err := db.GetFileByID(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("file %d not found", fileID)
	}

	chunkText, err := db.GetFileFirstChunk(ctx, fileID)
	if err != nil {
		return nil, err
	}

	// 1. Date extraction (content -> filename -> mtime fallback)
	dateStr := extractDate(chunkText)
	if dateStr == "" {
		dateStr = extractDate(rec.Filename)
	}
	if dateStr == "" {
		if rec.MtimeNS > 0 {
			dateStr = time.Unix(0, rec.MtimeNS).Format("2006-01-02")
		} else {
			dateStr = time.Now().Format("2006-01-02")
		}
	}

	// 2. Top virtual collection label
	colName, _, _ := db.GetFileTopCollection(ctx, fileID)
	catLabel := collectionLabelMap[colName]
	if catLabel == "" && colName != "" {
		catLabel = sanitizeToken(colName)
	}
	if catLabel == "" {
		catLabel = "Belge"
	}

	// 3. First meaningful title / entity phrase
	title := extractMeaningfulTitle(chunkText, rec.Filename)

	parts := []string{dateStr, catLabel}
	if title != "" {
		parts = append(parts, title)
	}
	suggestedName := strings.Join(parts, "_") + rec.Ext
	suggestedPath := filepath.Join(filepath.Dir(rec.Path), suggestedName)

	return &RenameSuggestion{
		FileID:            rec.ID,
		CurrentPath:       rec.Path,
		CurrentFilename:   rec.Filename,
		SuggestedFilename: suggestedName,
		SuggestedPath:     suggestedPath,
		ExtractedDate:     dateStr,
		CategoryLabel:     catLabel,
		ExtractedTitle:    title,
		SuggestedBy:       "heuristic",
	}, nil
}

// ApplyRename renames a file on disk after explicit user approval, updates SQLite files/chunks,
// and logs an undoable entry in rename_history.
func ApplyRename(ctx context.Context, db *storage.DB, fileID int64, newFilename, suggestedBy string) (*storage.RenameHistoryRecord, error) {
	rec, err := db.GetFileByID(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("file %d not found", fileID)
	}

	cleanName := filepath.Base(strings.TrimSpace(newFilename))
	if cleanName == "" || cleanName == "." || cleanName == ".." {
		return nil, fmt.Errorf("invalid target filename: %q", newFilename)
	}
	if filepath.Ext(cleanName) == "" && rec.Ext != "" {
		cleanName += rec.Ext
	}

	newPath := filepath.Join(filepath.Dir(rec.Path), cleanName)
	if strings.EqualFold(newPath, rec.Path) {
		return nil, fmt.Errorf("new filename is identical to current filename")
	}

	// Refuse to overwrite an existing file
	if _, err := os.Stat(newPath); err == nil {
		return nil, fmt.Errorf("target file already exists: %s", newPath)
	}

	if err := os.Rename(rec.Path, newPath); err != nil {
		return nil, fmt.Errorf("os rename: %w", err)
	}

	info, err := os.Stat(newPath)
	mtimeNS := rec.MtimeNS
	if err == nil {
		mtimeNS = info.ModTime().UnixNano()
	}

	newExt := strings.ToLower(filepath.Ext(cleanName))
	if err := db.MoveFileRecord(ctx, rec.ID, newPath, cleanName, newExt, mtimeNS); err != nil {
		// Roll back filesystem rename if DB update failed
		_ = os.Rename(newPath, rec.Path)
		return nil, fmt.Errorf("update db after rename: %w", err)
	}

	if suggestedBy == "" {
		suggestedBy = "heuristic"
	}
	histID, err := db.InsertRenameHistory(ctx, rec.ID, rec.Path, newPath, suggestedBy)
	if err != nil {
		return nil, fmt.Errorf("insert rename_history: %w", err)
	}

	return db.GetRenameHistoryByID(ctx, histID)
}

// RevertRename restores a previously applied rename back to its original path on disk and in SQLite.
func RevertRename(ctx context.Context, db *storage.DB, historyID int64) (*storage.RenameHistoryRecord, error) {
	hist, err := db.GetRenameHistoryByID(ctx, historyID)
	if err != nil {
		return nil, err
	}
	if hist == nil {
		return nil, fmt.Errorf("rename history %d not found", historyID)
	}
	if hist.Status != "applied" {
		return nil, fmt.Errorf("rename history %d is already %s", historyID, hist.Status)
	}

	if _, err := os.Stat(hist.NewPath); err != nil {
		return nil, fmt.Errorf("renamed file no longer exists at %s: %w", hist.NewPath, err)
	}
	if _, err := os.Stat(hist.OldPath); err == nil {
		return nil, fmt.Errorf("cannot revert: original path %s is now occupied", hist.OldPath)
	}

	if err := os.Rename(hist.NewPath, hist.OldPath); err != nil {
		return nil, fmt.Errorf("os revert rename: %w", err)
	}

	info, err := os.Stat(hist.OldPath)
	var mtimeNS int64
	if err == nil {
		mtimeNS = info.ModTime().UnixNano()
	}

	oldName := filepath.Base(hist.OldPath)
	oldExt := strings.ToLower(filepath.Ext(oldName))
	if err := db.MoveFileRecord(ctx, hist.FileID, hist.OldPath, oldName, oldExt, mtimeNS); err != nil {
		_ = os.Rename(hist.OldPath, hist.NewPath)
		return nil, fmt.Errorf("update db after revert: %w", err)
	}

	if err := db.MarkRenameReverted(ctx, historyID); err != nil {
		return nil, fmt.Errorf("mark rename_history reverted: %w", err)
	}

	return db.GetRenameHistoryByID(ctx, historyID)
}

// IsSafeForAutoRename strictly filters out hidden/system files, developer folders,
// executables/code, standard repo docs, already YYYY-MM-DD_ formatted filenames,
// and any file inside a project or source-code tree.
func IsSafeForAutoRename(fullPath, filename, ext string) bool {
	return IsSafeForAutoRenameInRoot(fullPath, "", filename, ext)
}

func IsSafeForAutoRenameInRoot(fullPath, rootPath, filename, ext string) bool {
	if filename == "" || strings.HasPrefix(filename, ".") || strings.HasPrefix(filename, "~$") {
		return false
	}
	if reAlreadyFormatted.MatchString(filename) {
		return false
	}
	lowerName := strings.ToLower(filename)
	if _, blocked := autoRenameBlockedNames[lowerName]; blocked {
		return false
	}
	if _, allowed := autoRenameAllowedExts[strings.ToLower(ext)]; !allowed {
		return false
	}

	// Check every directory component for hidden or system/dev directories
	clean := filepath.Clean(filepath.Dir(fullPath))
	for _, seg := range strings.Split(filepath.ToSlash(clean), "/") {
		if seg == "" || strings.HasSuffix(seg, ":") {
			continue
		}
		if strings.HasPrefix(seg, ".") {
			return false
		}
		if _, blocked := autoRenameBlockedDirs[strings.ToLower(seg)]; blocked {
			return false
		}
	}

	// Refuse any file inside a project tree (.git, package.json, go.mod, Cargo.toml, pyproject.toml)
	// or inside any directory (or subdirectory) that contains source code files (.py, .go, .js, .ts, .rs, etc.).
	if hasProjectOrSourceAncestor(clean, rootPath) {
		return false
	}
	return true
}

func hasProjectOrSourceAncestor(dir, stopAtRoot string) bool {
	cur := filepath.Clean(dir)
	cleanStop := ""
	if stopAtRoot != "" {
		cleanStop = filepath.Clean(stopAtRoot)
	}

	maxDepth := 8
	if cleanStop == "" {
		maxDepth = 3
	}

	for depth := 0; depth < maxDepth; depth++ {
		entries, err := os.ReadDir(cur)
		if err == nil {
			for _, e := range entries {
				lower := strings.ToLower(e.Name())
				if _, isMarker := projectRootMarkers[lower]; isMarker {
					return true
				}
				if !e.IsDir() {
					if _, isSrc := sourceCodeExts[strings.ToLower(filepath.Ext(lower))]; isSrc {
						return true
					}
				}
			}
		}
		if cleanStop != "" && strings.EqualFold(cur, cleanStop) {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur || parent == "" {
			break
		}
		cur = parent
	}
	return false
}

// TryAutoRenameFile safely auto-renames a single indexed file ONLY when:
// - global auto_rename_enabled is true
// - the file's watched_root has auto_rename = 1
// - the file passes IsSafeForAutoRename (no project/code trees, no already-formatted names)
// - the file has not already been renamed.
func TryAutoRenameFile(ctx context.Context, db *storage.DB, fileID int64) (*storage.RenameHistoryRecord, bool, error) {
	if !db.IsAutoRenameEnabled(ctx) {
		return nil, false, nil
	}
	rec, err := db.GetFileByID(ctx, fileID)
	if err != nil || rec == nil || rec.Status != "indexed" {
		return nil, false, err
	}
	if !db.IsRootAutoRenameEnabled(ctx, rec.RootID) {
		return nil, false, nil
	}
	rootPath := db.GetWatchedRootPath(ctx, rec.RootID)
	if !IsSafeForAutoRenameInRoot(rec.Path, rootPath, rec.Filename, rec.Ext) {
		return nil, false, nil
	}
	alreadyRenamed, err := db.HasAppliedRenameHistory(ctx, rec.ID)
	if err != nil || alreadyRenamed {
		return nil, false, err
	}

	sug, err := SuggestRename(ctx, db, rec.ID)
	if err != nil || sug == nil || strings.EqualFold(sug.SuggestedFilename, rec.Filename) {
		return nil, false, err
	}

	// Resolve filename collisions cleanly (_2.._9) without overwriting existing files
	candidate := sug.SuggestedFilename
	dir := filepath.Dir(rec.Path)
	ext := filepath.Ext(candidate)
	stem := strings.TrimSuffix(candidate, ext)

	if _, statErr := os.Stat(filepath.Join(dir, candidate)); statErr == nil {
		foundFree := false
		for n := 2; n <= 9; n++ {
			alt := fmt.Sprintf("%s_%d%s", stem, n, ext)
			if _, serr := os.Stat(filepath.Join(dir, alt)); os.IsNotExist(serr) {
				candidate = alt
				foundFree = true
				break
			}
		}
		if !foundFree {
			return nil, false, nil
		}
	}

	hist, err := ApplyRename(ctx, db, rec.ID, candidate, "auto_heuristic")
	if err != nil {
		return nil, false, err
	}
	return hist, true, nil
}

// AutoRenameAllIndexed runs safe auto-rename ONLY across watched_roots explicitly opted in (auto_rename = 1)
// when global auto_rename_enabled is true. Pass rootID > 0 to scope to a single opted-in root.
func AutoRenameAllIndexed(ctx context.Context, db *storage.DB, onRenamed func(*storage.RenameHistoryRecord)) (renamedCount, skippedCount int, err error) {
	return AutoRenameRootIndexed(ctx, db, 0, onRenamed)
}

func AutoRenameRootIndexed(ctx context.Context, db *storage.DB, rootID int64, onRenamed func(*storage.RenameHistoryRecord)) (renamedCount, skippedCount int, err error) {
	if !db.IsAutoRenameEnabled(ctx) {
		return 0, 0, nil
	}
	files, err := db.ListIndexedFilesForAutoRename(ctx, rootID)
	if err != nil {
		return 0, 0, err
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return renamedCount, skippedCount, ctx.Err()
		}
		hist, didRename, rerr := TryAutoRenameFile(ctx, db, f.ID)
		if rerr != nil || !didRename {
			skippedCount++
			continue
		}
		renamedCount++
		if onRenamed != nil {
			onRenamed(hist)
		}
	}
	return renamedCount, skippedCount, nil
}

// RevertAllAutoRenames reverts all active auto_heuristic renames in reverse chronological order.
func RevertAllAutoRenames(ctx context.Context, db *storage.DB) (revertedCount, failedCount int, errs []string, err error) {
	applied, err := db.ListAppliedAutoRenames(ctx)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, h := range applied {
		if _, rerr := RevertRename(ctx, db, h.ID); rerr != nil {
			failedCount++
			errs = append(errs, fmt.Sprintf("#%d (%s): %v", h.ID, filepath.Base(h.NewPath), rerr))
			continue
		}
		revertedCount++
	}
	return revertedCount, failedCount, errs, nil
}

func extractDate(text string) string {
	if m := reISODate.FindStringSubmatch(text); len(m) == 4 {
		return fmt.Sprintf("%s-%s-%s", m[1], m[2], m[3])
	}
	if m := reTRDate.FindStringSubmatch(text); len(m) == 4 {
		return fmt.Sprintf("%s-%s-%s", m[3], m[2], m[1])
	}
	return ""
}

func extractMeaningfulTitle(text, fallbackFilename string) string {
	// Prefer first non-empty line or first 140 chars
	source := strings.TrimSpace(text)
	if idx := strings.IndexByte(source, '\n'); idx > 0 && idx < 120 {
		source = source[:idx]
	}

	words := strings.FieldsFunc(source, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})

	var picked []string
	totalLen := 0
	for _, w := range words {
		clean := sanitizeToken(w)
		lower := strings.ToLower(clean)
		if len(clean) < 3 {
			continue
		}
		if _, isStop := stopWords[lower]; isStop {
			continue
		}
		// Skip pure numbers like "2026" or "14850"
		if isAllDigits(clean) {
			continue
		}
		picked = append(picked, capitalizeASCII(clean))
		totalLen += len(clean)
		if len(picked) >= 3 || totalLen >= 26 {
			break
		}
	}

	if len(picked) == 0 {
		base := strings.TrimSuffix(fallbackFilename, filepath.Ext(fallbackFilename))
		return sanitizeToken(base)
	}
	return strings.Join(picked, "_")
}

var trReplacer = strings.NewReplacer(
	"ç", "c", "Ç", "C",
	"ğ", "g", "Ğ", "G",
	"ı", "i", "İ", "I",
	"ö", "o", "Ö", "O",
	"ş", "s", "Ş", "S",
	"ü", "u", "Ü", "U",
)

func sanitizeToken(s string) string {
	s = trReplacer.Replace(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func capitalizeASCII(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
