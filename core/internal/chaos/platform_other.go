//go:build !windows

package chaos

import (
	"fmt"
	"os"
)

func isLinkOrReparsePoint(_ string, info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

func toLongPath(path string) string {
	return path
}

type ProcessMetrics struct {
	WorkingSetBytes     uint64
	PeakWorkingSetBytes uint64
	CPUTimeSeconds      float64
}

func SampleProcessMetrics(_ int) (*ProcessMetrics, error) {
	return nil, fmt.Errorf("process metrics sampling is implemented for Windows")
}
