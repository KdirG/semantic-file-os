package intelligence

import (
	"context"
	"fmt"

	"github.com/kadir/semantic-file-os/core/internal/storage"
)

const SemanticDuplicateThreshold = 0.95

type DuplicateFinding struct {
	OtherFileID int64
	MatchType   string // "exact_hash" | "semantic_near"
	Similarity  float64
}

// DetectDuplicatesForFile finds both exact (BLAKE3 hash) and semantic near-duplicate (vec_files cosine >= 0.95)
// counterparts for fileID and persists them into duplicate_pairs.
func DetectDuplicatesForFile(ctx context.Context, db *storage.DB, fileID int64, contentHash string, fileVecBlob []byte) ([]DuplicateFinding, error) {
	var findings []DuplicateFinding
	exactSet := make(map[int64]struct{})

	// 1. Exact BLAKE3 duplicates
	exactIDs, err := db.FindExactDuplicatesByHash(ctx, fileID, contentHash)
	if err != nil {
		return nil, fmt.Errorf("find exact duplicates: %w", err)
	}
	for _, otherID := range exactIDs {
		exactSet[otherID] = struct{}{}
		if err := db.UpsertDuplicatePair(ctx, fileID, otherID, "exact_hash", 1.0); err != nil {
			return nil, fmt.Errorf("upsert exact duplicate: %w", err)
		}
		findings = append(findings, DuplicateFinding{
			OtherFileID: otherID,
			MatchType:   "exact_hash",
			Similarity:  1.0,
		})
	}

	// 2. Semantic near-duplicates (vec_files cosine >= 0.95)
	if len(fileVecBlob) > 0 {
		nearMap, err := db.FindSemanticNearDuplicates(ctx, fileID, fileVecBlob, SemanticDuplicateThreshold)
		if err != nil {
			return nil, fmt.Errorf("find semantic duplicates: %w", err)
		}
		for otherID, sim := range nearMap {
			if _, isExact := exactSet[otherID]; isExact {
				continue
			}
			if err := db.UpsertDuplicatePair(ctx, fileID, otherID, "semantic_near", sim); err != nil {
				return nil, fmt.Errorf("upsert semantic duplicate: %w", err)
			}
			findings = append(findings, DuplicateFinding{
				OtherFileID: otherID,
				MatchType:   "semantic_near",
				Similarity:  sim,
			})
		}
	}

	return findings, nil
}
