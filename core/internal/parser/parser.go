package parser

import (
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"lukechampine.com/blake3"
)

const MaxTextFileBytes = 20 * 1024 * 1024 // 20 MB cap for plain-text reads

// Page represents extracted text from a single logical page (PDF page, Excel sheet, or single-page doc).
type Page struct {
	Number int
	Text   string
}

// Document holds the extracted text and metadata from a parsed file.
type Document struct {
	Pages     []Page
	MimeType  string
	PageCount int
	OCRUsed   bool
}

// SupportedExtensions lists all supported document and image extensions.
var SupportedExtensions = map[string]string{
	".txt":      "text/plain",
	".md":       "text/markdown",
	".markdown": "text/markdown",
	".csv":      "text/csv",
	".json":     "application/json",
	".yaml":     "application/yaml",
	".yml":      "application/yaml",
	".log":      "text/plain",
	".pdf":      "application/pdf",
	".docx":     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx":     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".png":      "image/png",
	".jpg":      "image/jpeg",
	".jpeg":     "image/jpeg",
	".webp":     "image/webp",
}

// IsSupported reports whether the file extension is supported by the parser.
func IsSupported(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	_, ok := SupportedExtensions[ext]
	return ok
}

// ParseFile dispatches to the pure-Go parser without OCR.
func ParseFile(path string) (*Document, error) {
	return ParseFileWithOCR(path, nil)
}

// ParseFileWithOCR dispatches to the appropriate pure-Go parser and uses OCR for images
// and scanned PDF pages (< 20 chars of selectable text).
func ParseFileWithOCR(path string, ocr OCRProvider) (*Document, error) {
	ext := strings.ToLower(filepath.Ext(path))
	mime, ok := SupportedExtensions[ext]
	if !ok {
		return nil, fmt.Errorf("unsupported extension: %s", ext)
	}

	var (
		doc *Document
		err error
	)
	switch ext {
	case ".pdf":
		doc, err = parsePDF(path)
		if err == nil && ocr != nil {
			enrichScannedPDFWithOCR(path, doc, ocr)
		}
	case ".docx":
		doc, err = parseDOCX(path)
	case ".xlsx":
		doc, err = parseXLSX(path)
	case ".png", ".jpg", ".jpeg", ".webp":
		doc, err = parseImageWithOCR(path, ocr)
	default:
		doc, err = parsePlainText(path)
	}
	if err != nil {
		return nil, err
	}
	doc.MimeType = mime
	if doc.PageCount == 0 {
		doc.PageCount = len(doc.Pages)
	}
	return doc, nil
}

// HashFile computes a streaming BLAKE3-256 hex digest without loading the file into RAM.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := blake3.New(32, nil)
	buf := make([]byte, 64*1024)
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func normalizeText(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF") // Strip UTF-8 BOM
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}
