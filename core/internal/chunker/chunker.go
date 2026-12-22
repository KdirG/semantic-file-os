package chunker

import (
	"strings"
	"unicode"

	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

// Options controls rune-based sliding-window chunking.
type Options struct {
	MaxRunes     int // Target maximum runes per chunk (default: 900)
	OverlapRunes int // Sliding window overlap in runes (default: 150)
}

func DefaultOptions() Options {
	return Options{
		MaxRunes:     900,
		OverlapRunes: 150,
	}
}

// ChunkDocument splits extracted document pages into overlapping, UTF-8 safe chunks
// aligned to paragraph or sentence/word boundaries when possible.
func ChunkDocument(doc *parser.Document, opts Options) []storage.ChunkInput {
	if opts.MaxRunes <= 0 {
		opts.MaxRunes = 900
	}
	if opts.OverlapRunes < 0 || opts.OverlapRunes >= opts.MaxRunes {
		opts.OverlapRunes = opts.MaxRunes / 6
	}

	var result []storage.ChunkInput
	chunkIdx := 0

	for _, page := range doc.Pages {
		runes := []rune(strings.TrimSpace(page.Text))
		if len(runes) == 0 {
			continue
		}

		start := 0
		for start < len(runes) {
			end := start + opts.MaxRunes
			if end >= len(runes) {
				end = len(runes)
			} else {
				end = findCleanBreak(runes, start, end)
			}

			text := strings.TrimSpace(string(runes[start:end]))
			if text != "" {
				result = append(result, storage.ChunkInput{
					ChunkIndex: chunkIdx,
					PageNum:    page.Number,
					CharStart:  start,
					CharEnd:    end,
					Content:    text,
				})
				chunkIdx++
			}

			if end >= len(runes) {
				break
			}
			nextStart := end - opts.OverlapRunes
			if nextStart <= start {
				nextStart = end
			}
			start = nextStart
		}
	}

	return result
}

// findCleanBreak searches backwards up to 20% of the window for a paragraph, sentence, or word break.
func findCleanBreak(runes []rune, start, end int) int {
	minBreak := start + int(float64(end-start)*0.8)

	// Prefer paragraph newline
	for i := end; i > minBreak; i-- {
		if runes[i-1] == '\n' {
			return i
		}
	}
	// Prefer sentence punctuation followed by whitespace
	for i := end; i > minBreak; i-- {
		r := runes[i-1]
		if (r == '.' || r == '!' || r == '?') && i < len(runes) && unicode.IsSpace(runes[i]) {
			return i
		}
	}
	// Fall back to any whitespace
	for i := end; i > minBreak; i-- {
		if unicode.IsSpace(runes[i-1]) {
			return i
		}
	}
	return end
}
