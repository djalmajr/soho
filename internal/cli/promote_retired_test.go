package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// promoteRetiredLine is the exact stderr every `soho promote` invocation
// answers with: Run's recovery boundary prints the refusal message with the
// "soho: " prefix and a newline, and nothing else is printed.
const promoteRetiredLine = "soho: promote is retired: the sub-orchestrator role it promoted is retired; the orchestrator plans and runs the team itself\n"

// retiredCalls reads the fake herdr call log of the fixture; an absent log
// means the fake was never invoked (the refusal must not reach the
// transport).
func retiredCalls(t *testing.T, env platform.Env) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(env.Get("SOHO_FAKECLI_CONFIG"), "herdr.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

// TestPromoteRetiredRefusesEveryInvocation pins the retirement of
// `soho promote`: every invocation — bare, with arguments, with hostile
// arguments, under SOHO_NOWRITE, under the hc transport and outside the
// Herdr session — answers the same fixed refusal with exit 2 and nothing
// else. The refusal runs before any transport, NOWRITE or caller gate, so
// the fake herdr call log stays empty and the fixture tree stays unchanged:
// the command reads and writes no shared state on any path.
func TestPromoteRetiredRefusesEveryInvocation(t *testing.T) {
	f := newCopiesFixture(t, nil)
	before := treePaths(t, f.root)
	cases := []struct {
		name   string
		mutate func(platform.Env) platform.Env
		args   []string
	}{
		{"bare", nil, []string{"promote"}},
		{"with arguments", nil, []string{"promote", "qualquer", "--flag"}},
		{"hostile arguments", nil, []string{"promote", "--", "-h", "--force", ".."}},
		{"read-only", func(e platform.Env) platform.Env { e["SOHO_NOWRITE"] = "1"; return e }, []string{"promote"}},
		{"hc transport", func(e platform.Env) platform.Env { e["SOHO_TRANSPORT"] = "hc"; return e }, []string{"promote"}},
		{"outside Herdr", func(e platform.Env) platform.Env {
			delete(e, "HERDR_ENV")
			delete(e, "HERDR_PANE_ID")
			delete(e, "HERDR_WORKSPACE_ID")
			return e
		}, []string{"promote"}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env := f.env.Clone()
			if tc.mutate != nil {
				env = tc.mutate(env)
			}
			code, out, errOut := f.run(t, env, tc.args...)
			if code != 2 || out != "" || errOut != promoteRetiredLine {
				t.Fatalf("code=%d out=%q stderr=%q; want exit 2, no stdout and exactly %q", code, out, errOut, promoteRetiredLine)
			}
			if calls := retiredCalls(t, env); len(calls) != 0 {
				t.Fatalf("the refusal called the transport: %#v", calls)
			}
		})
	}
	if after := treePaths(t, f.root); !reflect.DeepEqual(before, after) {
		t.Fatalf("the refusal touched the tree: before %#v after %#v", before, after)
	}
}

// TestPromoteRetiredHelpNamesTheRetirement: the help forms of the retired
// command exit 0 and print the usage line that names the retirement;
// `soho help promote` prints the same lines (SOH-307). No help form calls
// the transport.
func TestPromoteRetiredHelpNamesTheRetirement(t *testing.T) {
	f := newCopiesFixture(t, nil)
	for _, args := range [][]string{{"promote", "--help"}, {"promote", "-h"}, {"help", "promote"}} {
		code, out, errOut := f.run(t, f.env.Clone(), args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v: code=%d out=%q stderr=%q", args, code, out, errOut)
		}
		// The promote line itself names the retirement and the help exit.
		var line string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "soho promote ") {
				line = l
			}
		}
		if !strings.Contains(line, "# retired: the sub-orchestrator role it promoted is retired") || !strings.Contains(line, "only --help and -h exit 0") {
			t.Fatalf("%v: the promote help line does not name the retirement and the help exit: %q", args, line)
		}
		if calls := retiredCalls(t, f.env); len(calls) != 0 {
			t.Fatalf("%v called the transport: %#v", args, calls)
		}
	}
}
