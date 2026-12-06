//go:build !unix

package hcbackend

import "testing"

// makeFifo keeps the package compiling on platforms without named pipes.
// The jail fixtures that call it are native-macOS proofs anyway.
func makeFifo(t *testing.T, path string) {
	t.Helper()
	t.Skip("named pipes are a unix fixture")
}
