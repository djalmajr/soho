package kinds

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// OpenCodeVersionProbeTimeoutMs bounds the 'opencode --version' probe
// like the other process probes (10 s); a probe that does not answer in
// time counts as an unreadable version.
const OpenCodeVersionProbeTimeoutMs = 10000

// openCodeVersionRE picks the first dotted triple out of the
// 'opencode --version' output ('opencode v2.4.5' carries the v prefix).
var openCodeVersionRE = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`)

// ProbeOpenCodeVersion runs 'opencode --version' through the platform
// executor with env and a bounded timeout (the default when timeoutMs is
// not positive) and returns the dotted version it printed, on a clean
// exit only. A missing executable, a timeout, a nonzero exit or output
// without a dotted triple reports "", false: the version is unreadable.
func ProbeOpenCodeVersion(env platform.Env, timeoutMs int) (string, bool) {
	if timeoutMs <= 0 {
		timeoutMs = OpenCodeVersionProbeTimeoutMs
	}
	res := platform.RunCli(KindExe("opencode"), []string{"--version"}, platform.RunOptions{Context: context.Background(), Env: env, TimeoutMs: timeoutMs})
	if res.Error != "" || res.Status == nil || *res.Status != 0 {
		return "", false
	}
	version := openCodeVersionRE.FindString(res.Stdout)
	return version, version != ""
}

// OpenCodeMajorVersion parses the major element of a dotted version (the
// shape ProbeOpenCodeVersion returns); anything else reports 0, false.
func OpenCodeMajorVersion(version string) (int, bool) {
	head, _, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(head)
	if err != nil || major < 0 {
		return 0, false
	}
	return major, true
}
