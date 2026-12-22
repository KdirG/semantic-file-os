package parser

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"strings"

	_ "golang.org/x/image/webp"
)

// OCRProvider abstracts the ONNX PP-OCRv4 engine so parser has no circular dependency on ai/onnx.
type OCRProvider interface {
	RecognizeImage(img image.Image) (string, error)
}

func parseImageWithOCR(path string, ocr OCRProvider) (*Document, error) {
	if ocr == nil {
		return &Document{PageCount: 1, OCRUsed: false}, nil
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open image: %w", err)
	}
	defer f.Close()

	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}

	txt, err := ocr.RecognizeImage(img)
	if err != nil {
		return nil, fmt.Errorf("ocr image: %w", err)
	}
	txt = normalizeText(txt)

	doc := &Document{
		PageCount: 1,
		OCRUsed:   true,
	}
	if txt != "" {
		doc.Pages = []Page{{Number: 1, Text: txt}}
	}
	return doc, nil
}

// extractPDFEmbeddedJPEGs scans a PDF file for embedded JPEG streams (common in scanned PDFs)
// so scanned pages with < 20 chars of selectable text can be OCR'd in pure Go without Poppler/MuPDF.
func extractPDFEmbeddedJPEGs(path string, maxImages int) []image.Image {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	if maxImages <= 0 {
		maxImages = 20
	}

	soi := []byte{0xFF, 0xD8, 0xFF}
	eoi := []byte{0xFF, 0xD9}

	var imgs []image.Image
	offset := 0
	for len(imgs) < maxImages && offset < len(raw) {
		start := bytes.Index(raw[offset:], soi)
		if start < 0 {
			break
		}
		start += offset
		end := bytes.Index(raw[start+3:], eoi)
		if end < 0 {
			break
		}
		end = start + 3 + end + 2
		if end-start > 1024 {
			if img, _, derr := image.Decode(bytes.NewReader(raw[start:end])); derr == nil {
				imgs = append(imgs, img)
			}
		}
		offset = end
	}
	return imgs
}

func enrichScannedPDFWithOCR(path string, doc *Document, ocr OCRProvider) {
	if ocr == nil || doc == nil {
		return
	}

	// Count total selectable text length across pages
	nonEmptyPages := 0
	for _, p := range doc.Pages {
		if len(strings.TrimSpace(p.Text)) >= 20 {
			nonEmptyPages++
		}
	}

	// If every page already has selectable text (>= 20 chars), no OCR needed
	if doc.PageCount > 0 && nonEmptyPages >= doc.PageCount {
		return
	}

	jpegs := extractPDFEmbeddedJPEGs(path, 20)
	if len(jpegs) == 0 {
		return
	}

	existingByPage := make(map[int]string, len(doc.Pages))
	for _, p := range doc.Pages {
		existingByPage[p.Number] = p.Text
	}

	var merged []Page
	ocrApplied := false
	totalPages := doc.PageCount
	if len(jpegs) > totalPages {
		totalPages = len(jpegs)
	}

	for pageNum := 1; pageNum <= totalPages; pageNum++ {
		txt := strings.TrimSpace(existingByPage[pageNum])
		if len(txt) < 20 && pageNum-1 < len(jpegs) {
			if ocrTxt, err := ocr.RecognizeImage(jpegs[pageNum-1]); err == nil {
				ocrTxt = normalizeText(ocrTxt)
				if ocrTxt != "" {
					txt = ocrTxt
					ocrApplied = true
				}
			}
		}
		if txt != "" {
			merged = append(merged, Page{Number: pageNum, Text: txt})
		}
	}

	if ocrApplied {
		doc.Pages = merged
		doc.OCRUsed = true
	}
}
