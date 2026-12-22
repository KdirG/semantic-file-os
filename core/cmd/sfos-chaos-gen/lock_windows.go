//go:build windows

package main

import (
	"syscall"
	"time"

	"github.com/kadir/semantic-file-os/core/internal/chaos"
)

func runHoldLockHelper(paths []string) {
	var handles []syscall.Handle
	for _, p := range paths {
		if h, err := chaos.OpenExclusiveLock(p); err == nil {
			handles = append(handles, h)
		}
	}
	defer func() {
		for _, h := range handles {
			chaos.CloseHandle(h)
		}
	}()
	// Hold exclusive locks until parent kills this process
	time.Sleep(5 * time.Minute)
}
