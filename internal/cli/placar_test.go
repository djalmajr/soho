package cli

import (
	"testing"
)

// TestPlacarRegisteredLikeItsNeighbors pins the SOH-584 fatia 1 wiring: the
// command is in the native inventory, and the hc entry guard admits it, and the
// NOWRITE gate treats it like stats, its neighbor.
func TestPlacarRegisteredLikeItsNeighbors(t *testing.T) {
	if !knownCommands["placar"] {
		t.Fatal("placar is not in knownCommands")
	}
	// Unlike stats, placar runs under transport=hc: it reads only files a
	// native Core session writes, and the sessions it scores run there.
	if !hcCommandAllowed("placar") {
		t.Fatal("hc guard refuses placar; it must run under transport=hc")
	}
	if nowriteReadInvocation([]string{"placar"}) != nowriteReadInvocation([]string{"stats"}) {
		t.Fatal("the NOWRITE gate treats placar differently from stats")
	}
}

// TestPlacarHelp: the registered command answers its help lines from every
// exact help form, before any probe or state.
func TestPlacarHelp(t *testing.T) {
	env, cwd := commandFixture(t)
	for _, args := range [][]string{{"placar", "--help"}, {"placar", "-h"}, {"help", "placar"}} {
		code, out, errOut := runIn(t, args, env, cwd)
		if code != 0 || errOut != "" || out == "" || out != commandHelp("placar") {
			t.Fatalf("%v: code=%d out=%q err=%q; want exit 0 with the placar help lines", args, code, out, errOut)
		}
	}
}
