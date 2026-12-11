//go:build windows

package queue

import "io"

const queueUnsupported = true

func runWithQueue(_ runRequest, _ RunConfig, _, _ io.Writer) int {
	// Unreachable: Run prints the unsupported message and returns 2
	// before dispatching here.
	return 2
}
