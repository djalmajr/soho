package cli

// SOH-562 stage e: the release --close warning. The correction rounds of a
// slice stay chained to their original author and reviewer, so
// `release <worker> --close` warns once per held slice on stderr — never
// refuses, never changes the release's exit code (decisions 1 and 2) — when
// the worker holds the slice's last author round or its last review round
// and the slice's pending-findings ledger still carries open P0–P2 ids:
// keeping the worker lets the correction round reuse its context. A ledger
// that cannot be read is skipped silently and an accepted slice (empty
// Open) prints nothing (decision 3). The check reads only the state dir's
// dispatch sidecars and the ledger built on them: no refusal, no friction
// record, no roster, report or terminal write.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/rounds"
)

// releaseSidecarAgentRE mirrors the rounds package's sidecar name pattern:
// the worker name is the prefix the composed sidecar name carries before
// the dispatch stamp. The rounds package keeps those pieces private, so the
// CLI reads the worker from the sidecar's own name.
var releaseSidecarAgentRE = regexp.MustCompile(`^(.+)-(\d{8}T\d{6})(?:-(\d+))?\.dispatch\.json$`)

// releaseOpenFindingsWarning prints the SOH-562 stage e warning for every
// slice the worker holds whose pending-findings ledger still carries open
// P0–P2 ids: one line per slice on stderr, in slice key order. A slice
// whose ledger cannot be read is skipped silently and one whose Open is
// empty prints nothing (decision 3). The worker holds a slice when it is
// the author of the slice's last author round or the reviewer of its last
// review round — the sessions a correction round resolves to.
func releaseOpenFindingsWarning(sd, agent string) {
	if sd == "" || agent == "" {
		return
	}
	for _, key := range releaseWorkerSliceKeys(sd, agent) {
		ledger, err := rounds.LedgerOf(sd, key)
		if err != nil {
			// Decision 3: a ledger that cannot be read is skipped silently.
			continue
		}
		if len(ledger.Open) == 0 {
			// Decision 3: an accepted slice prints nothing.
			continue
		}
		if !releaseSliceRoundsHeldBy(sd, key, agent) {
			continue
		}
		ids := make([]string, 0, len(ledger.Open))
		for _, n := range ledger.Open {
			ids = append(ids, fmt.Sprintf("F%d", n))
		}
		_, _ = fmt.Fprintf(platform.Stderr, "soho: release: '%s' holds slice '%s' with open P0–P2 findings (%s) from %s; keeping it lets the correction round reuse its context\n",
			agent, key, strings.Join(ids, ", "), ledger.ReviewReport)
	}
}

// releaseWorkerSliceKeys lists the slice keys the worker dispatched to, in
// key order: the sidecars of the state dir's briefs and reports
// directories — the same two directories rounds.List reads — whose name
// carries the worker name and whose JSON records a slice key. A directory
// that cannot be read, an entry that is not a regular file, a name the
// dispatch pattern does not match and a sidecar without a usable slice key
// carry no key and are skipped, never an error.
func releaseWorkerSliceKeys(sd, agent string) []string {
	keys := []string{}
	seen := map[string]bool{}
	for _, dir := range []string{filepath.Join(sd, "briefs"), filepath.Join(sd, "reports")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".dispatch.json") {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			m := releaseSidecarAgentRE.FindStringSubmatch(entry.Name())
			if m == nil || m[1] != agent {
				continue
			}
			key := releaseSidecarSliceKey(filepath.Join(dir, entry.Name()))
			if key != "" && !seen[key] {
				seen[key] = true
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// releaseSidecarSliceKey reads one sidecar's slice key: the 'key' field of
// its 'slice' object. A sidecar that cannot be read, is not a JSON object
// or records no key returns "".
func releaseSidecarSliceKey(path string) string {
	raw, err := core.ReadScratchReport(path)
	if err != nil {
		return ""
	}
	value, err := jsonjs.Parse(raw)
	if err != nil {
		return ""
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		return ""
	}
	sliceValue, ok := obj.Get("slice")
	if !ok {
		return ""
	}
	slice, ok := sliceValue.(*jsonjs.Object)
	if !ok {
		return ""
	}
	keyValue, ok := slice.Get("key")
	if !ok {
		return ""
	}
	key, _ := keyValue.(string)
	return key
}

// releaseSliceRoundsHeldBy reports whether the worker holds the slice's
// last author round or its last review round. The rounds come from
// rounds.List in their recorded order, so the last record of each role kind
// is that kind's latest round: the author a correction round resolves to
// and the reviewer whose findings it rechecks. A sidecar whose name does
// not match the dispatch pattern carries no worker and never holds a round.
func releaseSliceRoundsHeldBy(sd, key, agent string) bool {
	lastAuthor, lastReviewer := "", ""
	for _, rec := range rounds.List(sd, key) {
		switch rec.RoleKind {
		case "author":
			lastAuthor = rec.Sidecar
		case "reviewer":
			lastReviewer = rec.Sidecar
		}
	}
	return releaseSidecarAgentOf(lastAuthor) == agent || releaseSidecarAgentOf(lastReviewer) == agent
}

// releaseSidecarAgentOf returns the worker name the sidecar path's name
// carries, "" when the path is empty or the name does not match the
// dispatch sidecar pattern.
func releaseSidecarAgentOf(path string) string {
	if path == "" {
		return ""
	}
	m := releaseSidecarAgentRE.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return ""
	}
	return m[1]
}
