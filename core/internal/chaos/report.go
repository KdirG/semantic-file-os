package chaos

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type FullReport struct {
	Timestamp     string             `json:"timestamp"`
	Mode          Mode               `json:"mode"`
	Seed          uint64             `json:"seed"`
	SandboxRoot   string             `json:"sandbox_root"`
	OverallPassed bool               `json:"overall_passed"`
	Manifest      *GeneratedManifest `json:"manifest"`
	Integrity     *IntegrityResult   `json:"integrity"`
	RenameCrash   *RenameCrashResult `json:"rename_crash"`
	Search        *SearchSuiteResult `json:"search"`
	Load          *LoadSuiteResult   `json:"load"`
	AllFindings   []string           `json:"all_findings"`
}

// WriteReports writes report.json and report.md into outDir with strictly measured values only.
func WriteReports(outDir string, rep *FullReport) (jsonPath, mdPath string, err error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", "", err
	}

	jsonPath = filepath.Join(outDir, "report.json")
	mdPath = filepath.Join(outDir, "report.md")

	rawJSON, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jsonPath, rawJSON, 0o644); err != nil {
		return "", "", err
	}

	md := renderMarkdownReport(rep)
	if err := os.WriteFile(mdPath, []byte(md), 0o644); err != nil {
		return "", "", err
	}
	return jsonPath, mdPath, nil
}

func renderMarkdownReport(r *FullReport) string {
	var b strings.Builder
	status := "PASS"
	if !r.OverallPassed {
		status = "FAIL"
	}

	b.WriteString(fmt.Sprintf("# sfos-chaos-gen Raporu (%s)\n\n", status))
	b.WriteString(fmt.Sprintf("- **Tarih:** %s\n", r.Timestamp))
	b.WriteString(fmt.Sprintf("- **Mod:** `%s` | **Seed:** `%d`\n", r.Mode, r.Seed))
	if r.Manifest != nil {
		b.WriteString(fmt.Sprintf("- **Üretilen Dosya Sayısı:** %d\n", r.Manifest.TotalFiles))
	}
	b.WriteString("\n## Özet Tablo\n\n")
	b.WriteString("| Test Paketi | Sonuç | Temel Ölçüm |\n")
	b.WriteString("|---|---|---|\n")

	if r.Integrity != nil {
		b.WriteString(fmt.Sprintf("| Bütünlük & Sahte Proje | %s | İndekslenen: %d/%d (%d ms), İzinsiz değişiklik: %d, Sahte proje ihlali: %d |\n",
			passStr(r.Integrity.Passed), r.Integrity.IndexedFiles, r.Integrity.ScannedFiles, r.Integrity.IndexDurationMs,
			len(r.Integrity.UnauthorizedChanges), len(r.Integrity.FakeProjectViolations)))
	}
	if r.RenameCrash != nil {
		b.WriteString(fmt.Sprintf("| Adlandırma & Çökme Kurtarma | %s | Toplu adlandırma/geri alma: %d/%d, Çökme sonrası kurtarma: %d, Uyumsuz DB yolu: %d |\n",
			passStr(r.RenameCrash.Passed), r.RenameCrash.AutoRenamedCount, r.RenameCrash.BulkRevertedCount,
			r.RenameCrash.RecoveredAfterCrash, len(r.RenameCrash.DesyncedDBPaths)))
	}
	if r.Search != nil {
		hybStr := "Ölçülmedi"
		if r.Search.HybridRRF.Measured {
			hybStr = fmt.Sprintf("Top-5 %.1f%% (Top-1 %.1f%%, %.1f ms)", r.Search.HybridRRF.Top5RatePct, r.Search.HybridRRF.Top1RatePct, r.Search.HybridRRF.AvgLatencyMs)
		}
		b.WriteString(fmt.Sprintf("| Arama (30 Türkçe Sorgu / %d dosya) | %s | FTS5 Top-5: %.1f%% (%.1f ms) — Hibrit: %s |\n",
			r.Search.CorpusSize, passStr(r.Search.Passed), r.Search.FTS5.Top5RatePct, r.Search.FTS5.AvgLatencyMs, hybStr))
	}
	if r.Load != nil {
		b.WriteString(fmt.Sprintf("| Yük Testi (%d dosya/sn, %s) | %s | %d dosya (%.1f/sn), Kuyruk boşalma: %.1f sn, İndekslenen: %d/%d, En yüksek RAM: %.1f MB, Ort. CPU: %.1f%%, Çökme: %v |\n",
			r.Load.TargetRatePerSec, r.Load.ConfiguredDuration, passStr(r.Load.Passed),
			r.Load.FilesInjected, r.Load.ActualRatePerSec, r.Load.QueueDrainDurationSec,
			r.Load.IndexedAfterDrain, r.Load.FilesInjected, r.Load.PeakRAMDuringDrainMB, r.Load.AvgCPUPercent, r.Load.DaemonCrashed))
	}

	if r.Integrity != nil {
		b.WriteString("\n## 1. Bütünlük, Kapsam ve Regresyon Kontrolleri\n\n")
		b.WriteString(fmt.Sprintf("- **İzinsiz Değişiklik/Silme:** %d\n", len(r.Integrity.UnauthorizedChanges)))
		b.WriteString(fmt.Sprintf("- **Otomatik Adlandırma Kapalıyken Adlandırılan:** %d (beklenen: 0)\n", r.Integrity.AutoRenameOffRenamed))
		b.WriteString(fmt.Sprintf("- **Seçilmeyen Klasörde Adlandırılan:** %d (beklenen: 0)\n", r.Integrity.AutoRenameUnselectedRenamed))
		b.WriteString(fmt.Sprintf("- **Seçilen Klasörde Adlandırılan:** %d\n", r.Integrity.AutoRenameSelectedRenamed))
		b.WriteString(fmt.Sprintf("- **Sahte Proje (`.git` + `package.json`) İhlali:** %d (beklenen: 0)\n", len(r.Integrity.FakeProjectViolations)))
		b.WriteString(fmt.Sprintf("- **Sade Kod Klasörü (`plain-code-app`) İhlali:** %d (beklenen: 0)\n", len(r.Integrity.PlainCodeViolations)))
		b.WriteString(fmt.Sprintf("- **260+ Karakterli Uzun Yollar:** %d / %d indekslendi\n", r.Integrity.LongPathsIndexed, r.Integrity.LongPathsTotal))
		b.WriteString(fmt.Sprintf("- **Yazısız Görseller (`vec_files`):** %d (beklenen: 0)\n", r.Integrity.TextlessImagesInVecIndex))

		if len(r.Integrity.UnindexedFiles) > 0 {
			b.WriteString(fmt.Sprintf("\n### İndekslenmeyen Dosyalar (%d)\n\n", len(r.Integrity.UnindexedFiles)))
			b.WriteString("| Dosya | Neden |\n|---|---|\n")
			for _, u := range r.Integrity.UnindexedFiles {
				b.WriteString(fmt.Sprintf("| `%s` | %s |\n", u.RelPath, u.Reason))
			}
		}
	}

	if r.Search != nil {
		b.WriteString(fmt.Sprintf("\n## 2. Arama Kalitesi (Tüm Korpus — 30 Türkçe Sorgu | Geçme Eşiği: Hibrit Top-5 ≥ %.1f%%)\n\n", r.Search.HybridRRF.PassThresholdPct))
		b.WriteString("| Motor | Ölçüldü mü? | Top-1 | Top-5 | Ort. Gecikme |\n")
		b.WriteString("|---|---|---|---|---|\n")
		b.WriteString(fmt.Sprintf("| FTS5 | Evet | %d/%d (%.1f%%) | %d/%d (%.1f%%) | %.2f ms |\n",
			r.Search.FTS5.Top1Hits, r.Search.FTS5.TotalQueries, r.Search.FTS5.Top1RatePct,
			r.Search.FTS5.Top5Hits, r.Search.FTS5.TotalQueries, r.Search.FTS5.Top5RatePct,
			r.Search.FTS5.AvgLatencyMs))
		if r.Search.HybridRRF.Measured {
			b.WriteString(fmt.Sprintf("| Hibrit RRF | Evet | %d/%d (%.1f%%) | %d/%d (%.1f%%) | %.2f ms |\n",
				r.Search.HybridRRF.Top1Hits, r.Search.HybridRRF.TotalQueries, r.Search.HybridRRF.Top1RatePct,
				r.Search.HybridRRF.Top5Hits, r.Search.HybridRRF.TotalQueries, r.Search.HybridRRF.Top5RatePct,
				r.Search.HybridRRF.AvgLatencyMs))
		} else {
			b.WriteString(fmt.Sprintf("| Hibrit RRF | Hayır (%s) | - | - | - |\n", r.Search.HybridRRF.Note))
		}

		if len(r.Search.FTS5.MissedTop5) > 0 {
			b.WriteString(fmt.Sprintf("\n### FTS5 Top-5'te Kaçan Sorgular (%d)\n\n", len(r.Search.FTS5.MissedTop5)))
			for _, m := range r.Search.FTS5.MissedTop5 {
				b.WriteString(fmt.Sprintf("- **#%d** `%s` → beklenen `%s`, dönen ilk 3: `%s`\n", m.ID, m.Query, m.ExpectedFile, strings.Join(m.Top3Returned, ", ")))
			}
		}
		if r.Search.HybridRRF.Measured && len(r.Search.HybridRRF.MissedTop5) > 0 {
			b.WriteString(fmt.Sprintf("\n### Hibrit RRF Top-5'te Kaçan Sorgular (%d)\n\n", len(r.Search.HybridRRF.MissedTop5)))
			for _, m := range r.Search.HybridRRF.MissedTop5 {
				b.WriteString(fmt.Sprintf("- **#%d** `%s` → beklenen `%s`, dönen ilk 3: `%s`\n", m.ID, m.Query, m.ExpectedFile, strings.Join(m.Top3Returned, ", ")))
			}
		}
	}

	if len(r.AllFindings) > 0 {
		b.WriteString("\n## Tespit Edilen Bulgular ve Uygulama Hataları\n\n")
		for _, f := range r.AllFindings {
			b.WriteString("- " + f + "\n")
		}
	} else {
		b.WriteString("\n## Bulgular\n\nTüm test paketleri hata olmadan geçti.\n")
	}

	return b.String()
}

func passStr(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

func NowISO() string {
	return time.Now().Format(time.RFC3339)
}
