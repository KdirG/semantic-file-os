package parser

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// parseDOCX extracts text from Word OOXML (.docx) using stdlib zip + xml.
func parseDOCX(path string) (*Document, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("open docx zip: %w", err)
	}
	defer zr.Close()

	var parts []*zip.File
	for _, f := range zr.File {
		name := strings.ToLower(f.Name)
		if name == "word/document.xml" ||
			(strings.HasPrefix(name, "word/header") && strings.HasSuffix(name, ".xml")) ||
			(strings.HasPrefix(name, "word/footer") && strings.HasSuffix(name, ".xml")) {
			parts = append(parts, f)
		}
	}
	sort.Slice(parts, func(i, j int) bool {
		// Ensure document.xml comes first
		if parts[i].Name == "word/document.xml" {
			return true
		}
		if parts[j].Name == "word/document.xml" {
			return false
		}
		return parts[i].Name < parts[j].Name
	})

	var out strings.Builder
	for _, f := range parts {
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", f.Name, err)
		}
		txt, err := extractWordXML(rc)
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", f.Name, err)
		}
		if txt != "" {
			if out.Len() > 0 {
				out.WriteString("\n\n")
			}
			out.WriteString(txt)
		}
	}

	text := normalizeText(out.String())
	if text == "" {
		return &Document{PageCount: 1}, nil
	}
	return &Document{
		Pages:     []Page{{Number: 1, Text: text}},
		PageCount: 1,
	}, nil
}

func extractWordXML(r io.Reader) (string, error) {
	dec := xml.NewDecoder(r)
	var b strings.Builder
	inText := false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab":
				b.WriteByte('\t')
			case "br":
				b.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				b.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				b.Write(t)
			}
		}
	}
	return strings.TrimSpace(b.String()), nil
}

// parseXLSX extracts cell values from Excel OOXML (.xlsx), one Page per worksheet.
func parseXLSX(path string) (*Document, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("open xlsx zip: %w", err)
	}
	defer zr.Close()

	var sharedStrings []string
	var sheets []*zip.File

	for _, f := range zr.File {
		lower := strings.ToLower(f.Name)
		switch {
		case lower == "xl/sharedstrings.xml":
			rc, err := f.Open()
			if err == nil {
				sharedStrings, _ = parseXLSXSharedStrings(rc)
				_ = rc.Close()
			}
		case strings.HasPrefix(lower, "xl/worksheets/sheet") && strings.HasSuffix(lower, ".xml"):
			sheets = append(sheets, f)
		}
	}

	sort.Slice(sheets, func(i, j int) bool {
		return sheets[i].Name < sheets[j].Name
	})

	pages := make([]Page, 0, len(sheets))
	for idx, sf := range sheets {
		rc, err := sf.Open()
		if err != nil {
			continue
		}
		txt, err := parseXLSXSheet(rc, sharedStrings)
		_ = rc.Close()
		if err != nil {
			continue
		}
		txt = normalizeText(txt)
		if txt != "" {
			pages = append(pages, Page{Number: idx + 1, Text: txt})
		}
	}

	return &Document{
		Pages:     pages,
		PageCount: len(sheets),
	}, nil
}

func parseXLSXSharedStrings(r io.Reader) ([]string, error) {
	dec := xml.NewDecoder(r)
	var stringsList []string
	var current strings.Builder
	inSI := false
	inT := false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return stringsList, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "si" {
				inSI = true
				current.Reset()
			} else if inSI && t.Name.Local == "t" {
				inT = true
			}
		case xml.EndElement:
			if t.Name.Local == "t" {
				inT = false
			} else if t.Name.Local == "si" {
				inSI = false
				stringsList = append(stringsList, current.String())
			}
		case xml.CharData:
			if inSI && inT {
				current.Write(t)
			}
		}
	}
	return stringsList, nil
}

func parseXLSXSheet(r io.Reader, shared []string) (string, error) {
	dec := xml.NewDecoder(r)
	var out strings.Builder
	var rowCells []string

	var cellType string
	var cellVal strings.Builder
	inVal := false
	inInlineT := false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out.String(), err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				rowCells = rowCells[:0]
			case "c":
				cellType = ""
				cellVal.Reset()
				for _, a := range t.Attr {
					if a.Name.Local == "t" {
						cellType = a.Value
						break
					}
				}
			case "v":
				inVal = true
			case "t":
				if cellType == "inlineStr" {
					inInlineT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inVal = false
			case "t":
				inInlineT = false
			case "c":
				val := strings.TrimSpace(cellVal.String())
				if cellType == "s" && val != "" {
					if idx, err := strconv.Atoi(val); err == nil && idx >= 0 && idx < len(shared) {
						val = shared[idx]
					}
				}
				if val != "" {
					rowCells = append(rowCells, val)
				}
			case "row":
				if len(rowCells) > 0 {
					out.WriteString(strings.Join(rowCells, " | "))
					out.WriteByte('\n')
				}
			}
		case xml.CharData:
			if inVal || inInlineT {
				cellVal.Write(t)
			}
		}
	}
	return out.String(), nil
}
