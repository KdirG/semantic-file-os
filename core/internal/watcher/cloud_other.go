//go:build !windows

package watcher

// IsCloudPlaceholder is a no-op on non-Windows platforms.
func IsCloudPlaceholder(path string) bool {
	return false
}
