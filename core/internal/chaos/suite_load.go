package chaos

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type LoadSuiteResult struct {
	Passed             bool     `json:"passed"`
	IsolationVerified  bool     `json:"isolation_verified"`
	DaemonDBPath       string   `json:"daemon_db_path"`
	TargetRatePerSec   int      `json:"target_rate_per_sec"`
	ConfiguredDuration string   `json:"configured_duration"`
	ActualDurationSec  float64  `json:"actual_duration_sec"`
	FilesInjected      int      `json:"files_injected"`
	ActualRatePerSec   float64  `json:"actual_rate_per_sec"`
	PeakRAMMB             float64  `json:"peak_ram_mb"`
	PeakRAMDuringDrainMB  float64  `json:"peak_ram_during_drain_mb"`
	FinalRAMMB            float64  `json:"final_ram_mb"`
	AvgCPUPercent         float64  `json:"avg_cpu_percent"`
	QueueDrainDurationSec float64  `json:"queue_drain_duration_sec"`
	DaemonCrashed         bool     `json:"daemon_crashed"`
	HealthOKAfterBurst    bool     `json:"health_ok_after_burst"`
	IndexedAfterDrain     int      `json:"indexed_after_drain"`
	Findings              []string `json:"findings"`
}

// RunDaemonLoadSuite launches a real sfos-daemon executable pointed strictly at an isolated
// sandbox DB, verifies it did NOT load any real user DB or roots, then injects 500 files/sec
// for the configured duration while sampling real OS RAM & CPU metrics.
func RunDaemonLoadSuite(ctx context.Context, sb *Sandbox, daemonBin string, duration time.Duration) (*LoadSuiteResult, error) {
	const targetRate = 500
	if duration <= 0 {
		duration = 10 * time.Second
	}

	res := &LoadSuiteResult{
		Passed:             true,
		TargetRatePerSec:   targetRate,
		ConfiguredDuration: duration.String(),
	}

	loadDB := filepath.Join(sb.RootDir, "load.db")
	loadDir := filepath.Join(sb.RootDir, "load-watch")
	if err := os.MkdirAll(loadDir, 0o755); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, daemonBin, "-addr", "127.0.0.1:0", "-db", loadDB, "-no-embed", "-no-ocr")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start sfos-daemon: %w", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	// 1. Wait for SFOS_READY handshake
	readyCh := make(chan [2]string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "SFOS_READY ") {
				var addr, token string
				for _, part := range strings.Fields(line)[1:] {
					if v, ok := strings.CutPrefix(part, "addr="); ok {
						addr = v
					} else if v, ok := strings.CutPrefix(part, "token="); ok {
						token = v
					}
				}
				if addr != "" && token != "" {
					readyCh <- [2]string{addr, token}
					return
				}
			}
		}
	}()

	var addr, token string
	select {
	case pair := <-readyCh:
		addr, token = pair[0], pair[1]
	case <-time.After(15 * time.Second):
		res.Passed = false
		res.DaemonCrashed = true
		res.Findings = append(res.Findings, "sfos-daemon 15 sn icinde SFOS_READY vermedi")
		return res, nil
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}
	apiGet := func(path string) (map[string]any, int, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, addr+path, nil)
		req.Header.Set("X-SFOS-Token", token)
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out, resp.StatusCode, nil
	}

	// 2. STRICT ISOLATION CHECK BEFORE STARTING TEST:
	// Abort immediately if daemon opened any real user DB or has any non-sandbox watched root!
	statsBody, code, err := apiGet("/api/v1/stats")
	if err != nil || code != http.StatusOK {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("daemon /stats erisilemedi: %v (HTTP %d)", err, code))
		return res, nil
	}
	actualDB, _ := statsBody["db_path"].(string)
	res.DaemonDBPath = actualDB
	if !strings.EqualFold(filepath.Clean(actualDB), filepath.Clean(loadDB)) {
		res.Passed = false
		res.IsolationVerified = false
		res.Findings = append(res.Findings, fmt.Sprintf("KRITIK IZOLASYON IHLALI: daemon test DB (%s) yerine (%s) acti — test baslamadan durduruldu", loadDB, actualDB))
		return res, nil
	}

	rootsBody, code, err := apiGet("/api/v1/roots")
	if err != nil || code != http.StatusOK {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("daemon /roots erisilemedi: %v", err))
		return res, nil
	}
	if rootsList, ok := rootsBody["roots"].([]any); ok && len(rootsList) > 0 {
		res.Passed = false
		res.IsolationVerified = false
		res.Findings = append(res.Findings, fmt.Sprintf("KRITIK IZOLASYON IHLALI: daemon %d adet harici/eski kok klasor yukledi — test durduruldu", len(rootsList)))
		return res, nil
	}
	res.IsolationVerified = true

	// 3. Register isolated load-watch root
	rootPayload, _ := json.Marshal(map[string]any{"path": loadDir, "is_network": false})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, addr+"/api/v1/roots", bytes.NewReader(rootPayload))
	req.Header.Set("X-SFOS-Token", token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("load-watch root eklenemedi: %v", err))
		return res, nil
	}
	_ = resp.Body.Close()

	// 4. Sample baseline process metrics & inject 500 files/sec (50 files per 100ms tick)
	pid := cmd.Process.Pid
	baseMetrics, _ := SampleProcessMetrics(pid)
	var peakBytes uint64
	if baseMetrics != nil {
		peakBytes = baseMetrics.PeakWorkingSetBytes
	}

	// Background metric sampler every 250ms
	sampleStop := make(chan struct{})
	sampleDone := make(chan struct{})
	go func() {
		defer close(sampleDone)
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-sampleStop:
				return
			case <-t.C:
				if m, serr := SampleProcessMetrics(pid); serr == nil {
					if m.PeakWorkingSetBytes > peakBytes {
						peakBytes = m.PeakWorkingSetBytes
					}
					if m.WorkingSetBytes > peakBytes {
						peakBytes = m.WorkingSetBytes
					}
				}
			}
		}
	}()

	const batchPer100ms = 50 // 50 * 10 = 500 files/sec
	totalTicks := int(duration / (100 * time.Millisecond))
	if totalTicks < 1 {
		totalTicks = 1
	}

	start := time.Now()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	injected := 0
	for tick := 0; tick < totalTicks; tick++ {
		for j := 0; j < batchPer100ms; j++ {
			injected++
			p := filepath.Join(loadDir, fmt.Sprintf("burst_%06d.txt", injected))
			_ = os.WriteFile(p, []byte(fmt.Sprintf("2026-12-22 yuk testi dosyasi #%d", injected)), 0o644)
		}
		if tick < totalTicks-1 {
			<-ticker.C
		}
	}
	elapsed := time.Since(start)
	burstPeakBytes := peakBytes

	// Poll /api/v1/stats until the indexing queue drains (indexed_count reaches injected or stabilizes for 3s, max 60s)
	drainStart := time.Now()
	lastIndexed := -1
	stableSince := time.Now()
	maxDrainWait := 60 * time.Second

	for time.Since(drainStart) < maxDrainWait {
		if st, sCode, sErr := apiGet("/api/v1/stats"); sErr == nil && sCode == http.StatusOK {
			if v, ok := st["indexed_count"].(float64); ok {
				cur := int(v)
				res.IndexedAfterDrain = cur
				if cur >= injected {
					break
				}
				if cur != lastIndexed {
					lastIndexed = cur
					stableSince = time.Now()
				} else if time.Since(stableSince) >= 3*time.Second && time.Since(drainStart) >= 3*time.Second {
					break
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	res.QueueDrainDurationSec = time.Since(drainStart).Seconds()

	close(sampleStop)
	<-sampleDone

	endMetrics, mErr := SampleProcessMetrics(pid)
	if mErr == nil && endMetrics != nil {
		if endMetrics.PeakWorkingSetBytes > peakBytes {
			peakBytes = endMetrics.PeakWorkingSetBytes
		}
		res.FinalRAMMB = float64(endMetrics.WorkingSetBytes) / (1024 * 1024)
		if baseMetrics != nil {
			wallSec := time.Since(start).Seconds()
			cpuDelta := endMetrics.CPUTimeSeconds - baseMetrics.CPUTimeSeconds
			if wallSec > 0 {
				res.AvgCPUPercent = (cpuDelta / (wallSec * float64(runtime.NumCPU()))) * 100.0
			}
		}
	}
	res.PeakRAMMB = float64(burstPeakBytes) / (1024 * 1024)
	res.PeakRAMDuringDrainMB = float64(peakBytes) / (1024 * 1024)
	res.ActualDurationSec = elapsed.Seconds()
	res.FilesInjected = injected
	if elapsed.Seconds() > 0 {
		res.ActualRatePerSec = float64(injected) / elapsed.Seconds()
	}

	// Verify daemon is still alive and responsive
	if _, hCode, hErr := apiGet("/api/v1/health"); hErr == nil && hCode == http.StatusOK {
		res.HealthOKAfterBurst = true
	} else {
		res.Passed = false
		res.DaemonCrashed = true
		res.Findings = append(res.Findings, fmt.Sprintf("Yuk testi sonrasi daemon yanit vermedi: %v (HTTP %d)", hErr, hCode))
	}

	if res.IndexedAfterDrain == 0 {
		res.Passed = false
		res.Findings = append(res.Findings, fmt.Sprintf("HATA: %d dosya eklendi ancak 0 dosya indekslendi (watcher/kuyruk calismadi)", injected))
	} else if res.IndexedAfterDrain < injected {
		res.Findings = append(res.Findings, fmt.Sprintf("BILGI: %d dosyadan kuyruk bosaldiginda %d tanesi indekslendi (%.1f sn icinde)",
			injected, res.IndexedAfterDrain, res.QueueDrainDurationSec))
	}

	return res, nil
}
