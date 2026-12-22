//go:build !windows

package main

import "time"

// runHoldLockHelper is a no-op lock helper on non-Windows platforms.
func runHoldLockHelper(_ []string) {
	time.Sleep(5 * time.Minute)
}
