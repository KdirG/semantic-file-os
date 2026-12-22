package onnx

import (
	"math"
	"testing"
)

func TestMeanPoolCentroidAndSerialization(t *testing.T) {
	// seqLen=3, dim=4, mask=[1, 1, 0] -> token 2 ignored
	hidden := []float32{
		1, 2, 3, 4,
		3, 4, 5, 6,
		99, 99, 99, 99, // masked out
	}
	mask := []int64{1, 1, 0}

	pooled := MeanPoolAndNormalize(hidden, mask, 3, 4)
	if len(pooled) != 4 {
		t.Fatalf("expected dim 4, got %d", len(pooled))
	}

	// Verify unit L2 norm
	var normSq float64
	for _, v := range pooled {
		normSq += float64(v) * float64(v)
	}
	if math.Abs(normSq-1.0) > 1e-5 {
		t.Fatalf("expected L2 norm 1.0, got %f", math.Sqrt(normSq))
	}

	// Verify serialize/deserialize roundtrip
	raw := SerializeFloat32(pooled)
	back := DeserializeFloat32(raw)
	if sim := CosineSimilarity(pooled, back); math.Abs(sim-1.0) > 1e-6 {
		t.Fatalf("expected roundtrip cosine 1.0, got %f", sim)
	}

	// Verify CentroidL2
	c := CentroidL2([][]float32{
		L2Normalize([]float32{1, 0, 0, 0}),
		L2Normalize([]float32{0, 1, 0, 0}),
	})
	expected := float32(1.0 / math.Sqrt(2))
	if math.Abs(float64(c[0]-expected)) > 1e-5 || math.Abs(float64(c[1]-expected)) > 1e-5 {
		t.Fatalf("unexpected centroid: %v", c)
	}
}
