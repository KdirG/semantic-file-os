package storage

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

const (
	rrfK                  = 60.0
	MinSemanticSimilarity = 0.845
)

type SearchResult struct {
	FileID        int64
	Path          string
	Filename      string
	Ext           string
	PageNum       int
	Score         float64 // Final ranking score (RRF for hybrid, BM25 for fts, Cosine for vector)
	FTSScore      float64
	SemanticScore float64
	MatchSource   string // "hybrid" | "semantic" | "fts"
	Snippet       string
}

// SearchFTS runs a BM25-ranked full-text search across indexed chunks and filenames,
// returning the best matching chunk per file.
func (d *DB) SearchFTS(ctx context.Context, rawQuery string, limit int) ([]SearchResult, error) {
	if limit <= 0 {
		limit = 20
	}

	ftsQuery := buildFTSQuery(rawQuery)
	if ftsQuery == "" {
		return nil, nil
	}

	const q = `
WITH fts_hits AS (
    SELECT
        c.file_id,
        f.path,
        f.filename,
        f.ext,
        c.page_num,
        bm25(chunks_fts, 1.0, 2.5) AS raw_bm25,
        snippet(chunks_fts, 0, '[', ']', '...', 20) AS snippet
    FROM chunks_fts
    JOIN chunks c ON c.id = chunks_fts.rowid
    JOIN files  f ON f.id = c.file_id
    WHERE chunks_fts MATCH ?
      AND f.status = 'indexed'
),
ranked AS (
    SELECT
        file_id,
        path,
        filename,
        ext,
        page_num,
        -raw_bm25 AS score,
        snippet,
        ROW_NUMBER() OVER (PARTITION BY file_id ORDER BY raw_bm25 ASC) AS rn
    FROM fts_hits
)
SELECT file_id, path, filename, ext, page_num, score, snippet
FROM ranked
WHERE rn = 1
ORDER BY score DESC
LIMIT ?;`

	rows, err := d.sqlDB.QueryContext(ctx, q, ftsQuery, limit)
	if err != nil {
		return nil, fmt.Errorf("fts search: %w", err)
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var r SearchResult
		if err := rows.Scan(&r.FileID, &r.Path, &r.Filename, &r.Ext, &r.PageNum, &r.Score, &r.Snippet); err != nil {
			return nil, err
		}
		r.FTSScore = r.Score
		r.MatchSource = "fts"
		results = append(results, r)
	}
	return results, rows.Err()
}

// SearchVector runs a sqlite-vec cosine KNN search on vec_chunks, returning the best matching chunk per file.
func (d *DB) SearchVector(ctx context.Context, queryVec []byte, limit int) ([]SearchResult, error) {
	if len(queryVec) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}

	// Fetch extra chunk candidates so deduplicating by file_id still yields `limit` distinct files.
	k := limit * 4
	if k < 50 {
		k = 50
	}

	const q = `
SELECT
    v.chunk_id,
    v.distance,
    c.file_id,
    f.path,
    f.filename,
    f.ext,
    c.page_num,
    c.content
FROM vec_chunks v
JOIN chunks c ON c.id = v.chunk_id
JOIN files  f ON f.id = c.file_id
WHERE v.embedding MATCH ?
  AND k = ?
  AND f.status = 'indexed'
ORDER BY v.distance ASC;`

	rows, err := d.sqlDB.QueryContext(ctx, q, queryVec, k)
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	defer rows.Close()

	seenFiles := make(map[int64]struct{}, limit)
	var results []SearchResult

	for rows.Next() {
		var (
			chunkID  int64
			distance float64
			r        SearchResult
			content  string
		)
		if err := rows.Scan(&chunkID, &distance, &r.FileID, &r.Path, &r.Filename, &r.Ext, &r.PageNum, &content); err != nil {
			return nil, err
		}
		if _, exists := seenFiles[r.FileID]; exists {
			continue
		}
		seenFiles[r.FileID] = struct{}{}

		// sqlite-vec cosine distance = 1 - cosine_similarity
		sim := 1.0 - distance
		if sim < MinSemanticSimilarity {
			continue
		}
		r.Score = sim
		r.SemanticScore = sim
		r.MatchSource = "semantic"
		r.Snippet = makePlainSnippet(content, 180)
		results = append(results, r)
		if len(results) >= limit {
			break
		}
	}
	return results, rows.Err()
}

// SearchHybridRRF fuses FTS5 (BM25) and sqlite-vec (Cosine) rankings via Reciprocal Rank Fusion:
// RRF(d) = 1/(k + rank_vec) + 1/(k + rank_fts), with k = 60.
func (d *DB) SearchHybridRRF(ctx context.Context, rawQuery string, queryVec []byte, limit int) ([]SearchResult, error) {
	if limit <= 0 {
		limit = 20
	}
	candidateLimit := limit * 3
	if candidateLimit < 50 {
		candidateLimit = 50
	}

	ftsHits, err := d.SearchFTS(ctx, rawQuery, candidateLimit)
	if err != nil {
		return nil, err
	}
	vecHits, err := d.SearchVector(ctx, queryVec, candidateLimit)
	if err != nil {
		return nil, err
	}

	merged := make(map[int64]*SearchResult, len(ftsHits)+len(vecHits))

	for rank, h := range vecHits {
		copyH := h
		copyH.Score = 1.0 / (rrfK + float64(rank+1))
		merged[h.FileID] = &copyH
	}

	for rank, h := range ftsHits {
		rrfAdd := 1.0 / (rrfK + float64(rank+1))
		if existing, ok := merged[h.FileID]; ok {
			existing.Score += rrfAdd
			existing.FTSScore = h.FTSScore
			existing.MatchSource = "hybrid"
			// Prefer FTS highlighted snippet when available
			if h.Snippet != "" {
				existing.Snippet = h.Snippet
			}
		} else {
			copyH := h
			copyH.Score = rrfAdd
			merged[h.FileID] = &copyH
		}
	}

	out := make([]SearchResult, 0, len(merged))
	for _, r := range merged {
		out = append(out, *r)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].SemanticScore > out[j].SemanticScore
	})

	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func makePlainSnippet(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

// buildFTSQuery sanitizes natural-language input into a safe FTS5 prefix query.
func buildFTSQuery(raw string) string {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(tokens) == 0 {
		return ""
	}

	parts := make([]string, 0, len(tokens))
	for _, t := range tokens {
		escaped := strings.ReplaceAll(t, `"`, `""`)
		if len([]rune(escaped)) >= 2 {
			parts = append(parts, fmt.Sprintf(`"%s"*`, escaped))
		} else {
			parts = append(parts, fmt.Sprintf(`"%s"`, escaped))
		}
	}

	if len(parts) <= 3 {
		return strings.Join(parts, " AND ")
	}
	return strings.Join(parts, " OR ")
}
