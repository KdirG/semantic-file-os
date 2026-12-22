package chaos

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/ai/onnx"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

type QueryEval struct {
	ID           int      `json:"id"`
	Query        string   `json:"query"`
	ExpectedFile string   `json:"expected_file"`
	FoundRank    int      `json:"found_rank"` // 0 = not in top 5
	LatencyMs    float64  `json:"latency_ms"`
	Top3Returned []string `json:"top3_returned"`
}

type ModeSearchReport struct {
	Measured         bool        `json:"measured"`
	Note             string      `json:"note,omitempty"`
	PassThresholdPct float64     `json:"pass_threshold_pct"`
	TotalQueries     int         `json:"total_queries"`
	Top1Hits         int         `json:"top1_hits"`
	Top5Hits         int         `json:"top5_hits"`
	Top1RatePct      float64     `json:"top1_rate_pct"`
	Top5RatePct      float64     `json:"top5_rate_pct"`
	AvgLatencyMs     float64     `json:"avg_latency_ms"`
	MissedTop5       []QueryEval `json:"missed_top5,omitempty"`
	Cases            []QueryEval `json:"cases,omitempty"`
}

type SearchSuiteResult struct {
	Passed       bool             `json:"passed"`
	CorpusSize   int              `json:"corpus_size"`
	FTS5         ModeSearchReport `json:"fts5"`
	HybridRRF    ModeSearchReport `json:"hybrid_rrf"`
	Findings     []string         `json:"findings"`
}

// RunSearchQualitySuite evaluates all 30 paraphrased Turkish queries against the ENTIRE indexed corpus,
// reporting FTS5 and Hybrid RRF results separately.
func RunSearchQualitySuite(
	ctx context.Context,
	db *storage.DB,
	manifest *GeneratedManifest,
	embedder *onnx.Embedder,
) (*SearchSuiteResult, error) {
	res := &SearchSuiteResult{
		Passed:     true,
		CorpusSize: manifest.TotalFiles,
	}

	// 1. Evaluate FTS5 across full corpus
	ftsRep := ModeSearchReport{
		Measured:         true,
		PassThresholdPct: 0, // Informational baseline for paraphrased queries
		TotalQueries:     len(manifest.SearchQueries),
	}
	var ftsTotalMs float64
	for _, qc := range manifest.SearchQueries {
		start := time.Now()
		hits, err := db.SearchFTS(ctx, qc.Query, 5)
		ms := float64(time.Since(start).Microseconds()) / 1000.0
		ftsTotalMs += ms
		if err != nil {
			res.Passed = false
			res.Findings = append(res.Findings, "FTS5 sorgu hatasi: "+err.Error())
			continue
		}
		ev := evaluateHits(qc, hits, ms)
		if ev.FoundRank == 1 {
			ftsRep.Top1Hits++
		}
		if ev.FoundRank >= 1 && ev.FoundRank <= 5 {
			ftsRep.Top5Hits++
		} else {
			ftsRep.MissedTop5 = append(ftsRep.MissedTop5, ev)
		}
		ftsRep.Cases = append(ftsRep.Cases, ev)
	}
	if ftsRep.TotalQueries > 0 {
		ftsRep.Top1RatePct = float64(ftsRep.Top1Hits) * 100.0 / float64(ftsRep.TotalQueries)
		ftsRep.Top5RatePct = float64(ftsRep.Top5Hits) * 100.0 / float64(ftsRep.TotalQueries)
		ftsRep.AvgLatencyMs = ftsTotalMs / float64(ftsRep.TotalQueries)
	}
	res.FTS5 = ftsRep

	// 2. Evaluate Hybrid RRF across full corpus (when ONNX embedder is provided)
	const hybridTop5Threshold = 80.0
	if embedder == nil {
		res.HybridRRF = ModeSearchReport{
			Measured:         false,
			PassThresholdPct: hybridTop5Threshold,
			Note:             "ONNX embedder devre disi (--with-onnx ile calistirildiginda olculur)",
			TotalQueries:     len(manifest.SearchQueries),
		}
	} else {
		hybRep := ModeSearchReport{
			Measured:         true,
			PassThresholdPct: hybridTop5Threshold,
			TotalQueries:     len(manifest.SearchQueries),
		}
		var hybTotalMs float64
		for _, qc := range manifest.SearchQueries {
			start := time.Now()
			qVec, err := embedder.EmbedQuery(qc.Query)
			if err != nil {
				res.Passed = false
				res.Findings = append(res.Findings, "EmbedQuery hatasi: "+err.Error())
				continue
			}
			hits, err := db.SearchHybridRRF(ctx, qc.Query, onnx.SerializeFloat32(qVec), 5)
			ms := float64(time.Since(start).Microseconds()) / 1000.0
			hybTotalMs += ms
			if err != nil {
				res.Passed = false
				res.Findings = append(res.Findings, "Hybrid RRF hatasi: "+err.Error())
				continue
			}
			ev := evaluateHits(qc, hits, ms)
			if ev.FoundRank == 1 {
				hybRep.Top1Hits++
			}
			if ev.FoundRank >= 1 && ev.FoundRank <= 5 {
				hybRep.Top5Hits++
			} else {
				hybRep.MissedTop5 = append(hybRep.MissedTop5, ev)
			}
			hybRep.Cases = append(hybRep.Cases, ev)
		}
		if hybRep.TotalQueries > 0 {
			hybRep.Top1RatePct = float64(hybRep.Top1Hits) * 100.0 / float64(hybRep.TotalQueries)
			hybRep.Top5RatePct = float64(hybRep.Top5Hits) * 100.0 / float64(hybRep.TotalQueries)
			hybRep.AvgLatencyMs = hybTotalMs / float64(hybRep.TotalQueries)
		}
		res.HybridRRF = hybRep

		// Strict expectation for Hybrid RRF: >= 80% Top-5 on paraphrased Turkish queries
		if hybRep.Top5RatePct < hybridTop5Threshold {
			res.Passed = false
			res.Findings = append(res.Findings, "Hibrit RRF Top-5 basari orani %80 hedefinin altinda kaldi")
		}
	}

	return res, nil
}

func evaluateHits(qc SearchQueryCase, hits []storage.SearchResult, ms float64) QueryEval {
	ev := QueryEval{
		ID:           qc.ID,
		Query:        qc.Query,
		ExpectedFile: qc.ExpectedFile,
		LatencyMs:    ms,
	}
	for i, h := range hits {
		name := filepath.Base(h.Path)
		if i < 3 {
			ev.Top3Returned = append(ev.Top3Returned, name)
		}
		if ev.FoundRank == 0 && strings.EqualFold(name, qc.ExpectedFile) {
			ev.FoundRank = i + 1
		}
	}
	return ev
}
