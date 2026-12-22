package onnx

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"sync"

	"github.com/amikos-tech/pure-onnx/ort"
)

const (
	DefaultMaxSeqLen = 256
	PassagePrefix    = "passage: "
	QueryPrefix      = "query: "
)

var (
	ortInitOnce sync.Once
	ortInitErr  error
)

// Embedder runs multilingual-e5-small ONNX inference using pure-onnx (zero CGO).
type Embedder struct {
	mu           sync.Mutex
	tokenizer    *UnigramTokenizer
	session      *ort.AdvancedSession
	inputIDs     *ort.Tensor[int64]
	attentionMsk *ort.Tensor[int64]
	tokenTypeIDs *ort.Tensor[int64]
	output       *ort.Tensor[float32]
	maxSeqLen    int
	dim          int
}

// NewEmbedder initializes the ONNX Runtime (auto-bootstrapping onnxruntime.dll if needed),
// loads the Unigram tokenizer, and prepares a reusable inference session.
func NewEmbedder(ctx context.Context, modelsDir string, logFn func(string)) (*Embedder, error) {
	assets, err := EnsureDefaultModel(ctx, modelsDir, logFn)
	if err != nil {
		return nil, err
	}

	ortInitOnce.Do(func() {
		if logFn != nil {
			logFn("ONNX Runtime (purego) baslatiliyor...")
		}
		if assets.ORTLibPath != "" {
			if err := ort.SetSharedLibraryPath(assets.ORTLibPath); err != nil {
				ortInitErr = err
				return
			}
			ortInitErr = ort.InitializeEnvironment()
		} else {
			ortInitErr = ort.InitializeEnvironmentWithBootstrap(
				ort.WithBootstrapCacheDir(assets.ORTCacheDir),
			)
		}
	})
	if ortInitErr != nil {
		return nil, fmt.Errorf("init onnx runtime: %w", ortInitErr)
	}

	tk, err := LoadUnigramTokenizer(assets.TokenizerPath)
	if err != nil {
		return nil, err
	}

	maxSeqLen := DefaultMaxSeqLen
	dim := EmbeddingDim

	inShape := ort.NewShape(1, int64(maxSeqLen))
	outShape := ort.NewShape(1, int64(maxSeqLen), int64(dim))

	inputIDsTensor, err := ort.NewEmptyTensor[int64](inShape)
	if err != nil {
		return nil, fmt.Errorf("alloc input_ids tensor: %w", err)
	}
	attnTensor, err := ort.NewEmptyTensor[int64](inShape)
	if err != nil {
		_ = inputIDsTensor.Destroy()
		return nil, fmt.Errorf("alloc attention_mask tensor: %w", err)
	}
	tokenTypeTensor, err := ort.NewEmptyTensor[int64](inShape)
	if err != nil {
		_ = inputIDsTensor.Destroy()
		_ = attnTensor.Destroy()
		return nil, fmt.Errorf("alloc token_type_ids tensor: %w", err)
	}
	outTensor, err := ort.NewEmptyTensor[float32](outShape)
	if err != nil {
		_ = inputIDsTensor.Destroy()
		_ = attnTensor.Destroy()
		_ = tokenTypeTensor.Destroy()
		return nil, fmt.Errorf("alloc output tensor: %w", err)
	}

	// Try 3-input signature (input_ids, attention_mask, token_type_ids) first,
	// falling back to 2-input XLM-RoBERTa signature (input_ids, attention_mask).
	sess, err := ort.NewAdvancedSession(
		assets.ModelPath,
		[]string{"input_ids", "attention_mask", "token_type_ids"},
		[]string{"last_hidden_state"},
		[]ort.Value{inputIDsTensor, attnTensor, tokenTypeTensor},
		[]ort.Value{outTensor},
		nil,
	)
	if err != nil {
		_ = tokenTypeTensor.Destroy()
		tokenTypeTensor = nil
		sess, err = ort.NewAdvancedSession(
			assets.ModelPath,
			[]string{"input_ids", "attention_mask"},
			[]string{"last_hidden_state"},
			[]ort.Value{inputIDsTensor, attnTensor},
			[]ort.Value{outTensor},
			nil,
		)
		if err != nil {
			_ = inputIDsTensor.Destroy()
			_ = attnTensor.Destroy()
			_ = outTensor.Destroy()
			return nil, fmt.Errorf("create onnx session: %w", err)
		}
	}

	return &Embedder{
		tokenizer:    tk,
		session:      sess,
		inputIDs:     inputIDsTensor,
		attentionMsk: attnTensor,
		tokenTypeIDs: tokenTypeTensor,
		output:       outTensor,
		maxSeqLen:    maxSeqLen,
		dim:          dim,
	}, nil
}

// Close releases the ONNX session and its bound tensors.
func (e *Embedder) Close() error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.session != nil {
		_ = e.session.Destroy()
		e.session = nil
	}
	if e.inputIDs != nil {
		_ = e.inputIDs.Destroy()
		e.inputIDs = nil
	}
	if e.attentionMsk != nil {
		_ = e.attentionMsk.Destroy()
		e.attentionMsk = nil
	}
	if e.tokenTypeIDs != nil {
		_ = e.tokenTypeIDs.Destroy()
		e.tokenTypeIDs = nil
	}
	if e.output != nil {
		_ = e.output.Destroy()
		e.output = nil
	}
	return nil
}

// EmbedPassage embeds a document chunk using the E5 asymmetric "passage: " prefix,
// attention-mask mean pooling, and L2 normalization.
func (e *Embedder) EmbedPassage(text string) ([]float32, error) {
	return e.embedWithPrefix(PassagePrefix + text)
}

// EmbedQuery embeds a search query or collection seed using the E5 asymmetric "query: " prefix,
// attention-mask mean pooling, and L2 normalization.
func (e *Embedder) EmbedQuery(text string) ([]float32, error) {
	return e.embedWithPrefix(QueryPrefix + text)
}

func (e *Embedder) embedWithPrefix(prefixed string) ([]float32, error) {
	ids, mask := e.tokenizer.Encode(prefixed, e.maxSeqLen)

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.session == nil {
		return nil, fmt.Errorf("embedder is closed")
	}

	copy(e.inputIDs.GetData(), ids)
	copy(e.attentionMsk.GetData(), mask)
	if e.tokenTypeIDs != nil {
		tt := e.tokenTypeIDs.GetData()
		for i := range tt {
			tt[i] = 0
		}
	}

	if err := e.session.Run(); err != nil {
		return nil, fmt.Errorf("onnx run: %w", err)
	}

	hidden := e.output.GetData()
	return MeanPoolAndNormalize(hidden, mask, e.maxSeqLen, e.dim), nil
}

// MeanPoolAndNormalize computes attention-mask weighted mean pooling over [seqLen, dim]
// and applies L2 normalization so cosine similarity equals dot product.
func MeanPoolAndNormalize(hidden []float32, mask []int64, seqLen, dim int) []float32 {
	pooled := make([]float32, dim)
	var validTokens float32

	for t := 0; t < seqLen; t++ {
		if mask[t] == 0 {
			continue
		}
		validTokens++
		offset := t * dim
		for d := 0; d < dim; d++ {
			pooled[d] += hidden[offset+d]
		}
	}

	if validTokens > 0 {
		inv := 1.0 / validTokens
		for d := 0; d < dim; d++ {
			pooled[d] *= inv
		}
	}

	return L2Normalize(pooled)
}

// CentroidL2 averages multiple chunk vectors and applies L2 normalization to produce a document vector.
func CentroidL2(vectors [][]float32) []float32 {
	if len(vectors) == 0 {
		return nil
	}
	dim := len(vectors[0])
	centroid := make([]float32, dim)
	for _, v := range vectors {
		if len(v) != dim {
			continue
		}
		for d := 0; d < dim; d++ {
			centroid[d] += v[d]
		}
	}
	inv := float32(1.0 / float64(len(vectors)))
	for d := 0; d < dim; d++ {
		centroid[d] *= inv
	}
	return L2Normalize(centroid)
}

// SerializeFloat32 encodes a float32 slice into little-endian bytes for sqlite-vec.
func SerializeFloat32(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:(i+1)*4], math.Float32bits(v))
	}
	return buf
}

// DeserializeFloat32 decodes little-endian float32 bytes back into a slice.
func DeserializeFloat32(raw []byte) []float32 {
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil
	}
	n := len(raw) / 4
	vec := make([]float32, n)
	for i := 0; i < n; i++ {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : (i+1)*4]))
	}
	return vec
}

// CosineSimilarity computes cosine similarity between two L2-normalized vectors (dot product).
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}
