//go:build windows

package chaos

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const fileAttributeReparsePoint = 0x0400

func isLinkOrReparsePoint(path string, info os.FileInfo) bool {
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil || attrs == syscall.INVALID_FILE_ATTRIBUTES {
		return false
	}
	return (attrs & fileAttributeReparsePoint) != 0
}

// toLongPath prepends \\?\ on Windows when path length approaches or exceeds MAX_PATH (260).
func toLongPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) {
		return path
	}
	clean := filepath.Clean(path)
	if len(clean) >= 240 && len(clean) >= 2 && clean[1] == ':' {
		return `\\?\` + clean
	}
	return clean
}

// OpenExclusiveLock opens path with FILE_SHARE_NONE on Windows so no other process can read it.
func OpenExclusiveLock(path string) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(toLongPath(path))
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(
		p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, // FILE_SHARE_NONE: exclusive lock
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

// CloseHandle closes a Windows handle.
func CloseHandle(h syscall.Handle) {
	if h != syscall.InvalidHandle && h != 0 {
		_ = syscall.CloseHandle(h)
	}
}

// ProcessMetrics holds real Windows process memory & CPU measurements.
type ProcessMetrics struct {
	WorkingSetBytes     uint64
	PeakWorkingSetBytes uint64
	CPUTimeSeconds      float64
}

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var (
	modPsapi                  = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemoryInfo  = modPsapi.NewProc("GetProcessMemoryInfo")
	modKernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGetProcessTimes       = modKernel32.NewProc("GetProcessTimes")
)

const processQueryLimitedInfo = 0x1000
const processVMRead = 0x0010

// SampleProcessMetrics queries real Working Set RAM, Peak RAM, and cumulative CPU time for a PID on Windows.
func SampleProcessMetrics(pid int) (*ProcessMetrics, error) {
	h, err := syscall.OpenProcess(processQueryLimitedInfo|processVMRead, false, uint32(pid))
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(h)

	var pmc processMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r1, _, e1 := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r1 == 0 {
		return nil, e1
	}

	var createTime, exitTime, kernelTime, userTime syscall.Filetime
	r2, _, e2 := procGetProcessTimes.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(&createTime)),
		uintptr(unsafe.Pointer(&exitTime)),
		uintptr(unsafe.Pointer(&kernelTime)),
		uintptr(unsafe.Pointer(&userTime)),
	)
	if r2 == 0 {
		return nil, e2
	}

	k100ns := uint64(kernelTime.HighDateTime)<<32 | uint64(kernelTime.LowDateTime)
	u100ns := uint64(userTime.HighDateTime)<<32 | uint64(userTime.LowDateTime)

	return &ProcessMetrics{
		WorkingSetBytes:     uint64(pmc.WorkingSetSize),
		PeakWorkingSetBytes: uint64(pmc.PeakWorkingSetSize),
		CPUTimeSeconds:      float64(k100ns+u100ns) / 1e7,
	}, nil
}
