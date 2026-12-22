package parser

import (
	"fmt"
	"strings"

	"github.com/dslipak/pdf"
)

// parsePDF extracts selectable text page-by-page using a pure-Go PDF parser.
// Scanned/image-only pages return empty text and will be routed to ONNX OCR in Phase 3.
func parsePDF(path string) (doc *Document, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("pdf parser panic recovered: %v", r)
		}
	}()

	r, err := pdf.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open pdf: %w", err)
	}

	numPages := r.NumPage()
	pages := make([]Page, 0, numPages)

	for i := 1; i <= numPages; i++ {
		p := r.Page(i)
		if p.V.IsNull() {
			continue
		}
		txt, perr := p.GetPlainText(nil)
		if perr != nil {
			continue
		}
		txt = normalizeText(collapseSpaces(txt))
		if txt != "" {
			pages = append(pages, Page{Number: i, Text: txt})
		}
	}

	return &Document{
		Pages:     pages,
		PageCount: numPages,
	}, nil
}

func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	spaceRun := 0
	for _, r := range s {
		if r == ' ' || r == '\t' {
			spaceRun++
			if spaceRun == 1 {
				b.WriteByte(' ')
			}
			continue
		}
		spaceRun = 0
		b.WriteRune(r)
	}
	return b.String()
}
