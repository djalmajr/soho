package wait

import (
	"github.com/djalmajr/soho/internal/gotest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SOH-714 (E2): each real `go test -json` fixture copied byte for byte from
// gojson-fixtures.keep/ gives its verdict under verifyNoTestRanJSON.
func TestVerifyNoTestsGoTestJSONFixtures(t *testing.T) {
	for _, tc := range []struct {
		file   string
		noRun  bool
		reason string
	}{
		{"one-test.jsonl", false, "one package ran a test"},
		{"mixed.jsonl", false, "one package ran a test, another has no test files"},
		{"no-tests-to-run.jsonl", true, "package pass with no test events"},
		{"no-test-files.jsonl", true, "package-level skip only (no test files)"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "gotestjson", tc.file))
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			if got := gotest.NoTestRan(strings.Fields("go test -json ./x/"), string(data)); got != tc.noRun {
				t.Fatalf("%s (%s): verifyNoTestRanJSON = %v, want %v", tc.file, tc.reason, got, tc.noRun)
			}
		})
	}
}

// SOH-714 (E3): a test-level skip did not run; with a package pass and no
// run/pass/fail test event, the stream is still a no-run.
func TestVerifyNoTestsGoTestJSONTestLevelSkip(t *testing.T) {
	// Only the test-level skip plus the package pass: a run event with a Test
	// would set ran, so this stream carries neither run nor pass for the test.
	output := "{\"Action\":\"skip\",\"Package\":\"example/x\",\"Test\":\"TestSkipped\",\"Elapsed\":0}\n" +
		"{\"Action\":\"pass\",\"Package\":\"example/x\",\"Elapsed\":0.01}\n"
	if !gotest.NoTestRan(strings.Fields("go test -json ./x/"), output) {
		t.Fatalf("test-level skip plus package pass: verifyNoTestRanJSON = false, want true (no-run)")
	}
}
