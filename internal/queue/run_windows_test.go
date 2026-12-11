//go:build windows

package queue

import (
	"bytes"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestRunWindowsUnsupported(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--", "true"}, RunConfig{Dir: "queue", Slots: 1, Env: platform.Env{"HOME": "C:\\home"}}, &out, &errBuf)
	if code != 2 {
		t.Fatalf("Run on Windows = %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), "soho queue: not supported on Windows yet") {
		t.Fatalf("Run stderr = %q, want the unsupported message", errBuf.String())
	}
}
