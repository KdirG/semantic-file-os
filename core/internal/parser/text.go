package parser

import (
	"fmt"
	"io"
	"os"
)

func parsePlainText(path string) (*Document, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open text file: %w", err)
	}
	defer f.Close()

	limited := io.LimitReader(f, MaxTextFileBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read text file: %w", err)
	}

	text := normalizeText(string(raw))
	if text == "" {
		return &Document{PageCount: 1}, nil
	}
	return &Document{
		Pages:     []Page{{Number: 1, Text: text}},
		PageCount: 1,
	}, nil
}
