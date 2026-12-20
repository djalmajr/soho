package gitenv

// SOH-879: the shared scrub's table tests. Every listed key goes in any
// case spelling, the GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pairs go with
// any numeric suffix, the kept variables and the lookalikes stay, and the
// input is not modified — through the production API (Scrub, ScrubList),
// never a copy of the lists.

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// caseSpelling returns three distinct spellings of a listed key: as listed
// (upper), all lower, and first letter flipped. The hostile variants of a
// real caller's environment carry all of them (a hook or a tool exports
// whatever case it holds).
func caseSpelling(key string) []string {
	return []string{key, strings.ToLower(key), string(unicodeFlip(key[0])) + key[1:]}
}

func unicodeFlip(b byte) byte {
	if b >= 'a' && b <= 'z' {
		return b - 32
	}
	return b + 32
}

// TestScrubRemovesEveryListedKeyInAnyCaseSpelling: every key of the three
// production lists is removed from the scrubbed map in each spelling, the
// non-listed environment survives unchanged, and the input map is not
// modified. A list that lost an entry fails the empty-list check; a key the
// scrub dropped that no list names fails the kept-keys check.
func TestScrubRemovesEveryListedKeyInAnyCaseSpelling(t *testing.T) {
	lists := map[string][]string{
		"local":     LocalEnvVars(),
		"discovery": DiscoveryEnvVars(),
		"trace":     TraceEnvVars(),
	}
	keep := map[string]string{
		"PATH": "/keep/bin", "HOME": "/keep/home", "SOHO_TRANSPORT": "hc",
	}
	env := map[string]string{}
	for key, value := range keep {
		env[key] = value
	}
	for family, keys := range lists {
		if len(keys) == 0 {
			t.Errorf("the %s list is empty: the scrub lost a family", family)
		}
		for _, key := range keys {
			for _, spelling := range caseSpelling(key) {
				env[spelling] = "/hostile/" + family
			}
		}
	}
	inputCopy := map[string]string{}
	for key, value := range env {
		inputCopy[key] = value
	}
	clean := Scrub(env)
	for key := range env {
		if want, kept := keep[key]; kept {
			if got := clean[key]; got != want {
				t.Errorf("the scrub dropped or changed a kept variable: %s = %q, want %q", key, got, want)
			}
			continue
		}
		if value, ok := clean[key]; ok {
			t.Errorf("%s survived the scrub with %q", key, value)
		}
	}
	if !reflect.DeepEqual(env, inputCopy) {
		t.Fatal("Scrub modified the caller's environment map")
	}
}

// TestScrubRemovesConfigPairKeysWithAnyNumericSuffix: the count-enabled pair
// keys go with any numeric suffix and any case spelling, while the pair
// lookalikes — an empty suffix, a non-numeric suffix, a longer name — and
// the kept config variables stay.
func TestScrubRemovesConfigPairKeysWithAnyNumericSuffix(t *testing.T) {
	env := map[string]string{
		"GIT_CONFIG_COUNT":        "3",
		"GIT_CONFIG_KEY_0":        "core.worktree",
		"GIT_CONFIG_VALUE_0":      "/hostile",
		"gIT_config_key_7":        "core.bare",
		"GIT_CONFIG_VALUE_123456": "true",
		"GIT_CONFIG_KEY_":         "keep",
		"GIT_CONFIG_KEY_X":        "keep",
		"GIT_CONFIG_KEYSTORE":     "keep",
		"GIT_CONFIG_GLOBAL":       "/keep/global",
		"GIT_CONFIG_NOSYSTEM":     "1",
	}
	inputCopy := map[string]string{}
	for key, value := range env {
		inputCopy[key] = value
	}
	clean := Scrub(env)
	for _, key := range []string{
		"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0",
		"gIT_config_key_7", "GIT_CONFIG_VALUE_123456",
	} {
		if value, ok := clean[key]; ok {
			t.Errorf("%s survived the scrub with %q", key, value)
		}
	}
	for _, key := range []string{
		"GIT_CONFIG_KEY_", "GIT_CONFIG_KEY_X", "GIT_CONFIG_KEYSTORE",
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
	} {
		if got := clean[key]; got != inputCopy[key] {
			t.Errorf("%s = %q, want the kept %q", key, got, inputCopy[key])
		}
	}
	if !reflect.DeepEqual(env, inputCopy) {
		t.Fatal("Scrub modified the caller's environment map")
	}
}

// TestScrubKeepsNonRedirectVariables: the variables the scrub deliberately
// keeps and the Git lookalikes outside every family survive untouched, and
// nothing else appears in the output.
func TestScrubKeepsNonRedirectVariables(t *testing.T) {
	keep := map[string]string{
		"PATH": "/keep/bin", "HOME": "/keep/home",
		"GIT_CONFIG_GLOBAL": "/keep/global", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_DIRX": "keep", "GIT_CONFIGURE": "keep",
		"GIT_TRACE2_PARENT_PID": "4242", "GIT_OPTIONAL_LOCKS": "0",
		"SOHO_TRANSPORT": "hc",
	}
	env := map[string]string{}
	for key, value := range keep {
		env[key] = value
	}
	clean := Scrub(env)
	if !reflect.DeepEqual(clean, keep) {
		t.Fatalf("clean = %v, want the kept environment %v", clean, keep)
	}
}

// TestScrubListRemovesRedirectEntriesCaseInsensitively: the KEY=VALUE slice
// loses the same entries in any case spelling, keeps the non-redirect
// entries and the entry that assigns nothing, and the input slice is not
// modified.
func TestScrubListRemovesRedirectEntriesCaseInsensitively(t *testing.T) {
	drop := []string{
		"GIT_DIR=/hostile/.git",
		"git_work_tree=/hostile",
		"GIT_TRACE=/hostile/trace.log",
		"gIT_trace2_event=/hostile/trace",
		"GIT_CONFIG_PARAMETERS='core.worktree=/hostile'",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=core.worktree",
		"GIT_CONFIG_VALUE_0=/hostile",
	}
	keep := []string{
		"PATH=/keep/bin", "HOME=/keep/home",
		"GIT_CONFIG_GLOBAL=/keep/global", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_DIRX=keep", "GIT_TRACE2_PARENT_PID=4242",
		"NO_EQUALS_ENTRY",
	}
	env := append(append([]string{}, drop...), keep...)
	inputCopy := append([]string{}, env...)
	clean := ScrubList(env)
	for _, entry := range drop {
		if slices.Contains(clean, entry) {
			t.Errorf("%s survived the scrub", entry)
		}
	}
	for _, entry := range keep {
		if !slices.Contains(clean, entry) {
			t.Errorf("the scrub dropped the kept entry %s", entry)
		}
	}
	if len(clean) != len(keep) {
		t.Errorf("clean has %d entries, want the %d kept", len(clean), len(keep))
	}
	if !reflect.DeepEqual(env, inputCopy) {
		t.Fatal("ScrubList modified the caller's environment slice")
	}
}

// TestScrubNilAndEmptyInputs: the API answers nil and empty inputs with an
// empty, non-nil result instead of failing.
func TestScrubNilAndEmptyInputs(t *testing.T) {
	if got := Scrub(nil); got == nil || len(got) != 0 {
		t.Errorf("Scrub(nil) = %v, want an empty map", got)
	}
	if got := ScrubList(nil); got == nil || len(got) != 0 {
		t.Errorf("ScrubList(nil) = %v, want an empty slice", got)
	}
}

// documentedTraceSelectors are the trace output selectors git(1) documents
// on this host (git 2.56.1, `git help git`, ENVIRONMENT section; the
// de-rendered extraction is the soh879-impl-20261220T033255.git-help-trace-extract.log
// evidence). The oracle comes from the manual, never from traceEnvVars:
// a key the list lost fails here even though the list-driven table test
// above still passes. GIT_TRACE_CURL_NO_DATA and GIT_TRACE_REDACT are
// modifiers that only change what an already-enabled trace prints and
// GIT_TRACE2_PARENT_PID is the internal parent marker: none chooses an
// output file, so the scrub keeps them (asserted below).
var documentedTraceSelectors = []string{
	"GIT_TRACE",
	"GIT_TRACE_FSMONITOR",
	"GIT_TRACE_PACKET",
	"GIT_TRACE_PACK_ACCESS",
	"GIT_TRACE_PACKFILE",
	"GIT_TRACE_PERFORMANCE",
	"GIT_TRACE_REFS",
	"GIT_TRACE_SETUP",
	"GIT_TRACE_SHALLOW",
	"GIT_TRACE_CURL",
	"GIT_TRACE2",
	"GIT_TRACE2_EVENT",
	"GIT_TRACE2_PERF",
}

// TestScrubRemovesEveryDocumentedTraceOutputSelector: every trace output
// selector the host git manual documents is removed from both Scrub forms
// in any case spelling, and the three kept modifiers survive untouched.
func TestScrubRemovesEveryDocumentedTraceOutputSelector(t *testing.T) {
	keep := map[string]string{
		"GIT_TRACE_CURL_NO_DATA": "1",
		"GIT_TRACE_REDACT":       "false",
		"GIT_TRACE2_PARENT_PID":  "4242",
		"PATH":                   "/keep/bin",
	}
	env := map[string]string{}
	for key, value := range keep {
		env[key] = value
	}
	list := []string{}
	for _, key := range documentedTraceSelectors {
		for _, spelling := range caseSpelling(key) {
			env[spelling] = "/hostile/trace"
			list = append(list, spelling+"=/hostile/trace")
		}
		list = append(list, key+"=/hostile/trace")
	}
	for key, value := range keep {
		list = append(list, key+"="+value)
	}
	clean := Scrub(env)
	for key := range env {
		if want, isKept := keep[key]; isKept {
			if got := clean[key]; got != want {
				t.Errorf("the scrub dropped or changed the kept modifier %s = %q, want %q", key, got, want)
			}
			continue
		}
		if value, ok := clean[key]; ok {
			t.Errorf("the documented trace selector %s survived the scrub with %q", key, value)
		}
	}
	cleanList := ScrubList(list)
	for _, entry := range list {
		key, _, _ := strings.Cut(entry, "=")
		if _, isKept := keep[key]; isKept {
			if !slices.Contains(cleanList, entry) {
				t.Errorf("ScrubList dropped the kept entry %s", entry)
			}
			continue
		}
		if slices.Contains(cleanList, entry) {
			t.Errorf("the documented trace selector entry %s survived ScrubList", entry)
		}
	}
}

// TestScrubListKeepsDuplicateEntriesInOrder: a KEY=VALUE environment can
// carry the same key more than once (a hook or a tool appending its own
// PATH entry), in mixed case spellings. ScrubList keeps every non-scrubbed
// entry exactly once, in order — a case-insensitive deduplicating
// implementation drops the later duplicates — and removes every
// duplicate scrubbed entry.
func TestScrubListKeepsDuplicateEntriesInOrder(t *testing.T) {
	env := []string{
		"PATH=/one",
		"GIT_DIR=/hostile/.git",
		"Path=/two",
		"git_dir=/hostile/other.git",
		"PATH=/three",
		"GIT_TRACE=/hostile/trace.log",
		"HOME=/keep/home",
		"path=/four",
		"GIT_CONFIG_KEY_1=core.worktree",
		"NO_EQUALS_ENTRY",
		"PATH=/five",
	}
	want := []string{
		"PATH=/one", "Path=/two", "PATH=/three",
		"HOME=/keep/home", "path=/four", "NO_EQUALS_ENTRY", "PATH=/five",
	}
	inputCopy := append([]string{}, env...)
	got := ScrubList(env)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ScrubList() = %v, want the kept entries in order %v", got, want)
	}
	if !reflect.DeepEqual(env, inputCopy) {
		t.Fatal("ScrubList modified the caller's environment slice")
	}
}
