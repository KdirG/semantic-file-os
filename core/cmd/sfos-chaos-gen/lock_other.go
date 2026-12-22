//go:build !windows

package main

import "time"

func runHoldLockHelper(_ []string) {
	time.Sleep(5 * time.Minute)
}
