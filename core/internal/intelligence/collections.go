package intelligence

import (
	"context"
	"fmt"
	"sort"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

const (
	// MinE5CollectionThreshold reflects multilingual-e5-small's calibrated cosine floor.
	MinE5CollectionThreshold = 0.85
	// SecondaryRelativeMargin prevents noisy secondary labels far below the #1 category.
	SecondaryRelativeMargin = 0.025
)

type CollectionCentroid struct {
	ID        int64
	Name      string
	Threshold float64
	Vec       []float32
}

// SyncCollectionCentroids ensures every semantic_rule virtual collection has an L2-normalized
// centroid vector computed from its seed_query (using E5 "query: " prefix).
func SyncCollectionCentroids(ctx context.Context, db *storage.DB, embedder *onnx.Embedder) ([]CollectionCentroid, error) {
	cols, err := db.ListCollections(ctx)
	if err != nil {
		return nil, fmt.Errorf("list collections: %w", err)
	}

	centroids := make([]CollectionCentroid, 0, len(cols))
	for _, c := range cols {
		if c.SeedQuery == "" {
			continue
		}

		var vec []float32
		if len(c.CentroidBlob) == onnx.EmbeddingDim*4 {
			vec = onnx.DeserializeFloat32(c.CentroidBlob)
		} else if embedder != nil {
			vec, err = embedder.EmbedQuery(c.SeedQuery)
			if err != nil {
				return nil, fmt.Errorf("embed collection %q: %w", c.Name, err)
			}
			if err := db.UpdateCollectionCentroid(ctx, c.ID, onnx.SerializeFloat32(vec)); err != nil {
				return nil, fmt.Errorf("save centroid for %q: %w", c.Name, err)
			}
		}

		if len(vec) == onnx.EmbeddingDim {
			thresh := c.Threshold
			if thresh < MinE5CollectionThreshold {
				thresh = MinE5CollectionThreshold
			}
			centroids = append(centroids, CollectionCentroid{
				ID:        c.ID,
				Name:      c.Name,
				Threshold: thresh,
				Vec:       vec,
			})
		}
	}

	return centroids, nil
}

// ClassifyFile assigns a document's L2-normalized centroid vector to matching virtual collections.
// Enforces threshold >= 0.85 and keeps secondary categories only if within 0.025 of the top score.
func ClassifyFile(ctx context.Context, db *storage.DB, fileID int64, fileVec []float32, centroids []CollectionCentroid, maxCollections int) ([]storage.CollectionMatch, error) {
	if len(fileVec) == 0 || len(centroids) == 0 {
		return nil, nil
	}
	if maxCollections <= 0 {
		maxCollections = 2
	}

	var candidates []storage.CollectionMatch
	for _, c := range centroids {
		sim := onnx.CosineSimilarity(fileVec, c.Vec)
		if sim >= c.Threshold {
			candidates = append(candidates, storage.CollectionMatch{
				CollectionID: c.ID,
				Score:        sim,
			})
		}
	}

	if len(candidates) == 0 {
		if err := db.ReplaceAutoFileCollections(ctx, fileID, nil); err != nil {
			return nil, err
		}
		return nil, nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].Score > candidates[j].Score
	})

	topScore := candidates[0].Score
	filtered := make([]storage.CollectionMatch, 0, maxCollections)
	filtered = append(filtered, candidates[0])

	for i := 1; i < len(candidates) && len(filtered) < maxCollections; i++ {
		if topScore-candidates[i].Score <= SecondaryRelativeMargin {
			filtered = append(filtered, candidates[i])
		}
	}

	if err := db.ReplaceAutoFileCollections(ctx, fileID, filtered); err != nil {
		return nil, err
	}
	return filtered, nil
}
