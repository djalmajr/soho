package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPlacarRegisteredLikeItsNeighbors pins the SOH-584 wiring: the command
// is in the native inventory, the hc entry guard admits it (the review F2
// fix: placar reads only the state dir files and resolves the state dir
// without the transport's write side), and the NOWRITE gate admits exactly
// the read-only flag grammar of the command — unlike stats, which the gate
// still refuses.
func TestPlacarRegisteredLikeItsNeighbors(t *testing.T) {
	if !knownCommands["placar"] {
		t.Fatal("placar is not in knownCommands")
	}
	// Unlike stats, placar runs under transport=hc: it reads only files a
	// native Core session writes, and the sessions it scores run there.
	if !hcCommandAllowed("placar") {
		t.Fatal("hc guard refuses placar; it must run under transport=hc")
	}
	// The NOWRITE gate admits the read shapes and refuses everything else
	// before it runs (SOH-584 review F2).
	for _, args := range [][]string{{"placar"}, {"placar", "--json"}, {"placar", "--since", "1d"}, {"placar", "--from", "2026-12-01"}, {"placar", "--since", "1d", "--json"}} {
		if !nowriteReadInvocation(args) {
			t.Fatalf("the NOWRITE gate refuses the read shape %v", args)
		}
	}
	for _, args := range [][]string{{"placar", "extra"}, {"placar", "--frobb"}, {"placar", "--since"}, {"placar", "--since", "--from", "x"}, {"placar", "--jsonl"}, {"placar", "--json", "--jsonl"}, {"placar", "outcome"}, {"placar", "outcome", "s1", "merged"}} {
		if nowriteReadInvocation(args) {
			t.Fatalf("the NOWRITE gate admits the shape %v placar does not accept", args)
		}
	}
}

// TestPlacarNowriteRunCreatesNothing runs the command end to end under
// SOHO_NOWRITE=1 with a state dir that does not exist: the invocation is
// admitted, exits 0 with the empty JSON array, and creates no state — no
// workspace directory, no roster, no friction log (SOH-584 review F2).
func TestPlacarNowriteRunCreatesNothing(t *testing.T) {
	env, cwd := commandFixture(t)
	env["SOHO_NOWRITE"] = "1"
	code, out, errOut := runIn(t, []string{"placar", "--json"}, env, cwd)
	if code != 0 || errOut != "" || out != "[]\n" {
		t.Fatalf("nowrite placar: code=%d out=%q err=%q; want exit 0 with []", code, out, errOut)
	}
	state := env["SOHO_DIR"]
	for _, p := range []string{filepath.Join(state, "ws"), filepath.Join(state, "ws", "briefs"), filepath.Join(state, "ws", "agents.tsv"), filepath.Join(state, "friction.log")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("the NOWRITE run created %q: %v", p, err)
		}
	}
	if _, err := os.Stat(cwd); err != nil {
		t.Fatal(err)
	}
}

// TestPlacarNowriteRefusesWrites: the writing forms are refused before they
// run under SOHO_NOWRITE=1 — --jsonl and the outcome subcommand write
// placar.jsonl (SOH-584 fatia 2 decision 6); the plain read stays admitted
// (TestPlacarNowriteRunCreatesNothing).
func TestPlacarNowriteRefusesWrites(t *testing.T) {
	env, cwd := commandFixture(t)
	env["SOHO_NOWRITE"] = "1"
	for _, args := range [][]string{{"placar", "--jsonl"}, {"placar", "outcome", "s1", "merged"}, {"placar", "outcome"}} {
		code, out, errOut := runIn(t, args, env, cwd)
		if code != 2 || out != "" || !strings.Contains(errOut, "SOHO_NOWRITE") {
			t.Fatalf("%v: code=%d out=%q err=%q; want the NOWRITE refusal", args, code, out, errOut)
		}
	}
	state := env["SOHO_DIR"]
	if _, err := os.Stat(filepath.Join(state, "placar.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("the refused run created placar.jsonl: %v", err)
	}
}

// TestPlacarHelp: the registered command answers its help lines from every
// exact help form, before any probe or state; the help carries the --jsonl
// and outcome forms (SOH-584 fatia 2 decision 7).
func TestPlacarHelp(t *testing.T) {
	env, cwd := commandFixture(t)
	for _, args := range [][]string{{"placar", "--help"}, {"placar", "-h"}, {"help", "placar"}} {
		code, out, errOut := runIn(t, args, env, cwd)
		if code != 0 || errOut != "" || out == "" || out != commandHelp("placar") {
			t.Fatalf("%v: code=%d out=%q err=%q; want exit 0 with the placar help lines", args, code, out, errOut)
		}
		if !strings.Contains(out, "--jsonl") || !strings.Contains(out, "outcome") {
			t.Fatalf("%v: the help lost the --jsonl/outcome forms: %q", args, out)
		}
	}
}
