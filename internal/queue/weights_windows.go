//go:build windows

package queue

import "io"

func weightsCmd(_ []string, _ RunConfig, _, stderr io.Writer) int {
	_, _ = io.WriteString(stderr, "soho queue: not supported on Windows yet\n")
	return 2
}
