//go:build windows

package queue

import "path/filepath"

// fileIdentity keeps the path as the identity on Windows.
func fileIdentity(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}
