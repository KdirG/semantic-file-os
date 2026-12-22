package onnx

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const metaspace = "\u2581" // SentencePiece '▁'

type hfTokenizerJSON struct {
	AddedTokens []struct {
		ID      int    `json:"id"`
		Content string `json:"content"`
		Special bool   `json:"special"`
	} `json:"added_tokens"`
	Model struct {
		Type  string            `json:"type"`
		UnkID int               `json:"unk_id"`
		Vocab []json.RawMessage `json:"vocab"`
	} `json:"model"`
}

type vocabEntry struct {
	id    int64
	score float64
}

// UnigramTokenizer is a pure-Go HuggingFace tokenizer.json reader for SentencePiece Unigram models
// (such as XLM-RoBERTa / multilingual-e5-small) with zero CGO or Rust dependencies.
type UnigramTokenizer struct {
	vocab      map[string]vocabEntry
	maxPieceLen int
	bosID      int64
	eosID      int64
	padID      int64
	unkID      int64
}

// LoadUnigramTokenizer parses a HuggingFace tokenizer.json file into memory.
func LoadUnigramTokenizer(path string) (*UnigramTokenizer, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read tokenizer.json: %w", err)
	}

	var cfg hfTokenizerJSON
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse tokenizer.json: %w", err)
	}

	if cfg.Model.Type != "Unigram" {
		return nil, fmt.Errorf("unsupported tokenizer model type %q (expected Unigram)", cfg.Model.Type)
	}

	tk := &UnigramTokenizer{
		vocab: make(map[string]vocabEntry, len(cfg.Model.Vocab)),
		bosID: 0, // <s>
		padID: 1, // <pad>
		eosID: 2, // </s>
		unkID: int64(cfg.Model.UnkID),
	}

	for _, at := range cfg.AddedTokens {
		switch at.Content {
		case "<s>":
			tk.bosID = int64(at.ID)
		case "<pad>":
			tk.padID = int64(at.ID)
		case "</s>":
			tk.eosID = int64(at.ID)
		case "<unk>":
			tk.unkID = int64(at.ID)
		}
	}

	for idx, item := range cfg.Model.Vocab {
		var pair [2]json.RawMessage
		if err := json.Unmarshal(item, &pair); err != nil {
			continue
		}
		var piece string
		var score float64
		if err := json.Unmarshal(pair[0], &piece); err != nil {
			continue
		}
		if err := json.Unmarshal(pair[1], &score); err != nil {
			continue
		}
		tk.vocab[piece] = vocabEntry{id: int64(idx), score: score}
		if n := len(piece); n > tk.maxPieceLen {
			tk.maxPieceLen = n
		}
	}

	if len(tk.vocab) == 0 {
		return nil, fmt.Errorf("tokenizer.json contains empty vocabulary")
	}

	return tk, nil
}

// Encode tokenizes text into fixed-length (maxLen) input_ids and attention_mask slices
// suitable for XLM-RoBERTa / multilingual-e5-small ONNX models.
func (t *UnigramTokenizer) Encode(text string, maxLen int) (inputIDs []int64, attentionMask []int64) {
	inputIDs = make([]int64, maxLen)
	attentionMask = make([]int64, maxLen)
	for i := range inputIDs {
		inputIDs[i] = t.padID
	}

	normalized := normalizeForSentencePiece(text)
	var pieceIDs []int64
	if normalized != "" {
		// Split on whitespace and prepend SentencePiece metaspace '▁' to each word.
		words := strings.Fields(normalized)
		for _, w := range words {
			ids := t.encodeWord(metaspace + w)
			pieceIDs = append(pieceIDs, ids...)
			if len(pieceIDs) >= maxLen-2 {
				pieceIDs = pieceIDs[:maxLen-2]
				break
			}
		}
	}

	// Wrap with <s> ... </s>
	pos := 0
	inputIDs[pos] = t.bosID
	attentionMask[pos] = 1
	pos++

	for _, id := range pieceIDs {
		if pos >= maxLen-1 {
			break
		}
		inputIDs[pos] = id
		attentionMask[pos] = 1
		pos++
	}

	inputIDs[pos] = t.eosID
	attentionMask[pos] = 1

	return inputIDs, attentionMask
}

// encodeWord performs Viterbi DP over the Unigram vocabulary to find the highest-scoring segmentation.
func (t *UnigramTokenizer) encodeWord(word string) []int64 {
	n := len(word)
	if n == 0 {
		return nil
	}

	// Build UTF-8 rune byte boundaries
	boundaries := make([]int, 0, n+1)
	for i := range word {
		boundaries = append(boundaries, i)
	}
	boundaries = append(boundaries, n)
	m := len(boundaries) - 1 // number of runes

	const negInf = -1e18
	bestScore := make([]float64, m+1)
	bestPrev := make([]int, m+1)
	bestID := make([]int64, m+1)
	for i := 1; i <= m; i++ {
		bestScore[i] = negInf
		bestPrev[i] = -1
		bestID[i] = t.unkID
	}

	for i := 0; i < m; i++ {
		if bestScore[i] <= negInf/2 {
			continue
		}
		startByte := boundaries[i]
		matched := false
		for j := i + 1; j <= m; j++ {
			endByte := boundaries[j]
			if endByte-startByte > t.maxPieceLen {
				break
			}
			sub := word[startByte:endByte]
			if entry, ok := t.vocab[sub]; ok {
				cand := bestScore[i] + entry.score
				if cand > bestScore[j] {
					bestScore[j] = cand
					bestPrev[j] = i
					bestID[j] = entry.id
				}
				matched = true
			}
		}
		// Fallback for unknown single rune
		if !matched {
			cand := bestScore[i] - 20.0
			if cand > bestScore[i+1] {
				bestScore[i+1] = cand
				bestPrev[i+1] = i
				bestID[i+1] = t.unkID
			}
		}
	}

	// Backtrack
	var rev []int64
	for cur := m; cur > 0; {
		prev := bestPrev[cur]
		if prev < 0 {
			rev = append(rev, t.unkID)
			cur--
			continue
		}
		rev = append(rev, bestID[cur])
		cur = prev
	}

	// Reverse in place
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

func normalizeForSentencePiece(s string) string {
	s = norm.NFKC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// L2Normalize normalizes a vector in-place to unit L2 norm.
func L2Normalize(vec []float32) []float32 {
	var sumSq float64
	for _, v := range vec {
		sumSq += float64(v) * float64(v)
	}
	if sumSq == 0 {
		return vec
	}
	invNorm := float32(1.0 / math.Sqrt(sumSq))
	for i := range vec {
		vec[i] *= invNorm
	}
	return vec
}
