package archtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// noticeFiles lists, per module, the license files whose full text
// THIRD_PARTY_NOTICES.md must carry verbatim. The default is LICENSE; the
// C code of modernc.org/libc (musl) and modernc.org/sqlite (SQLite) carries
// its own third-party notices, which travel with the module.
var noticeFiles = map[string][]string{
	"modernc.org/libc":   {"LICENSE", "LICENSE-3RD-PARTY.md"},
	"modernc.org/sqlite": {"LICENSE", "LICENSE-SQLITE", "LICENSE-3RD-PARTY.md"},
}

// TestThirdPartyNoticesMatchBinaryDeps fails when a module contained in the
// released binary (go list -deps ./cmd/soho) is missing from
// THIRD_PARTY_NOTICES.md, its recorded version differs, or one of its
// license texts does not match the file in the module cache.
func TestThirdPartyNoticesMatchBinaryDeps(t *testing.T) {
	root := moduleRoot(t)
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if and .Module .Module.Version}}{{.Module.Path}} {{.Module.Version}}{{end}}", "./cmd/soho")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/soho: %v", err)
	}
	deps := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		deps[fields[0]] = fields[1]
	}
	if len(deps) == 0 {
		t.Fatal("go list -deps reported no modules")
	}
	raw, err := os.ReadFile(filepath.Join(root, "THIRD_PARTY_NOTICES.md"))
	if err != nil {
		t.Fatalf("read THIRD_PARTY_NOTICES.md: %v", err)
	}
	heading := regexp.MustCompile(`(?m)^## (\S+) (\S+)$`)
	recorded := map[string]string{}
	for _, m := range heading.FindAllStringSubmatch(string(raw), -1) {
		recorded[m[1]] = m[2]
	}
	for path, version := range deps {
		if path == "github.com/djalmajr/soho" {
			continue
		}
		got, ok := recorded[path]
		if !ok {
			t.Errorf("module %s %s is in the binary but missing from THIRD_PARTY_NOTICES.md", path, version)
			continue
		}
		if got != version {
			t.Errorf("module %s: notices say %s, binary uses %s", path, got, version)
		}
		dirCmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", path)
		dirCmd.Dir = root
		dirOut, err := dirCmd.Output()
		if err != nil {
			t.Fatalf("go list -m -f {{.Dir}} %s: %v", path, err)
		}
		files := noticeFiles[path]
		if files == nil {
			files = []string{"LICENSE"}
		}
		for _, name := range files {
			data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dirOut)), name))
			if err != nil {
				t.Fatalf("read license %s of %s: %v", name, path, err)
			}
			if !strings.Contains(string(raw), string(data)) {
				t.Errorf("module %s: THIRD_PARTY_NOTICES.md does not carry the full text of %s", path, name)
			}
		}
	}
}
