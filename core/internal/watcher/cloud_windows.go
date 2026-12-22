//go:build windows

package watcher

import (
	"syscall"
)

const (
	fileAttributeOffline            = 0x00001000
	fileAttributeRecallOnOpen       = 0x00040000
	fileAttributeRecallOnDataAccess = 0x00400000
)

// IsCloudPlaceholder reports whether a Windows file is an unhydrated OneDrive / cloud-only
// placeholder whose read would trigger a network download.
func IsCloudPlaceholder(path string) bool {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil || attrs == syscall.INVALID_FILE_ATTRIBUTES {
		return false
	}
	const cloudMask = fileAttributeOffline | fileAttributeRecallOnOpen | fileAttributeRecallOnDataAccess
	return (attrs & cloudMask) != 0
}
