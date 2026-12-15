package spawn

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func TestSoh507GuidancePrintedOnce(t *testing.T) {
	var errOut strings.Builder
	old := platform.Stderr
	platform.Stderr = &errOut
	t.Cleanup(func() { platform.Stderr = old })

	res := core.RoleSettings{Kind: "grok", KindFrom: "role file", KindFromDistributedFrontmatter: true}
	warnDistributedKind("scouter", res)
	out := errOut.String()
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("E3 guidance lines=%q, want exactly one line", out)
	}
	for _, want := range []string{"scouter", "grok", "role file", "role.scouter.kind", "lane.build.kind"} {
		if !strings.Contains(out, want) {
			t.Fatalf("E3 guidance %q missing %q", out, want)
		}
	}

	errOut.Reset()
	warnDistributedKind("scouter", core.RoleSettings{Kind: "pi", KindFrom: "lane build (project)"})
	if errOut.String() != "" {
		t.Fatalf("lane-decided kind printed guidance: %q", errOut.String())
	}
	warnDistributedKind("scouter", core.RoleSettings{Kind: "grok", KindFrom: "role file"})
	if errOut.String() != "" {
		t.Fatalf("operator role-file kind printed guidance: %q", errOut.String())
	}
}
