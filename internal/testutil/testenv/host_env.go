package testenv

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// HostPath preserves discovery of native tools when a fixture prepends its fakes.
func HostPath() string { return os.Getenv("PATH") }

// HostSystemRoot preserves Windows loader/tool discovery in explicit child environments.
func HostSystemRoot() string { return os.Getenv("SystemRoot") }

// HostPublicDir locates a Windows fixture root outside the current user's profile.
func HostPublicDir() string { return os.Getenv("PUBLIC") }

// HostRaceOptions preserves the invoking race detector configuration in child binaries.
func HostRaceOptions() string { return os.Getenv("GORACE") }

// HostGoCache lets native Go fixture builds reuse the configured build cache.
func HostGoCache() string { return os.Getenv("GOCACHE") }

// HostGoRoot locates the native toolchain for relocated Go fixture binaries.
func HostGoRoot() string { return os.Getenv("GOROOT") }

// HostRustupHome locates the installed native Cargo toolchain after HOME isolation.
func HostRustupHome() string { return os.Getenv("RUSTUP_HOME") }

// HostTempDir preserves a caller's scratch root when launching a native helper.
func HostTempDir() string { return os.Getenv("TMPDIR") }

// hostHome is the home folder from before a suite replaces HOME.
var hostHome = readHostHome()

func readHostHome() string { return os.Getenv("HOME") }

// HostGoModCache locates the downloaded modules for a build of soho that
// runs with an isolated HOME: without it, the build downloads them again,
// or fails when the test turns the module proxy off.
func HostGoModCache(t testing.TB) string {
	t.Helper()
	cmd := exec.Command("go", "env", "GOMODCACHE")
	if hostHome != "" {
		cmd.Env = append(cmd.Environ(), "HOME="+hostHome)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go env GOMODCACHE: %v", err)
	}
	return strings.TrimSpace(string(out))
}
