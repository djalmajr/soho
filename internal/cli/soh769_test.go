package cli

// SOH-769: `soho dispatch --format concise|detailed` (default detailed)
// through one writer object (dispatch_output.go) built at flag parse and
// handed only to the emit seams. Concise keeps {agent, wait_status, report}
// plus verdict, verdict_effective, partial, findings and warnings when
// present and non-empty, in that order (the correction round keeps
// verdict_effective and partial right after verdict, so a concise reader
// never sees a pass where the detailed line's effective verdict is fail);
// the detailed lines below are the byte-identical goldens captured on
// the pre-change baseline (HEAD before the stage-b edits; capture logs
// soh769b-impl-20261217T145018.md.capture*.log) for every emitter path:
// sent with --no-wait, waited and done, duplicate, not received, blocked and
// write error. The field sets are ported from refs/archive/
// 20261216/soh591-format-concise.

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// The baseline goldens, normalized with $ROOT for the fixture root and a
// held composition stamp (pinnedFixtureEpoch).
const (
	soh769GoldSubmitted = `{"wait_status":"submitted","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"auto_approved":0}`
	soh769GoldDone      = `{"wait_status":"done","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":true,"verdict":"pass","findings":0,"severity":{"P0":0,"P1":0,"P2":0,"P3":0},"verdict_effective":"pass","env":2,"auto_approved":0}`
	soh769GoldDuplicate = `{"wait_status":"duplicate","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"auto_approved":0,"duplicate_of":"$ROOT/state/ws/briefs/worker-20260929T000000.md"}`
	soh769GoldNotRecv   = `{"wait_status":"not-received","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false}`
	soh769GoldBlocked   = `{"wait_status":"blocked","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"auto_approved":0,"cause":"codex-hooks-review"}`
	soh769GoldWriteErr  = `{"wait_status":"error","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"raw":"uncertain transport failure"}`
)

// soh769Report is the held-stamp report path the goldens name.
const soh769Report = "$ROOT/state/ws/reports/worker-20260929T000000.md"

// soh769Normalize folds one dispatch JSON line into the comparison form
// the goldens carry (SOH-806). The baseline replaced the fixture root
// with $ROOT in the raw line, and the comparison stays byte for byte
// outside the root's path strings: no scalar is parsed or respelled, so
// a line differing from the golden only in number spelling fails, and
// the Windows port is text folding only — inside a string that carries
// the root, the product's JSON-escaped backslash separators fold to
// slashes and the root alone becomes $ROOT as the baseline did.
func soh769Normalize(t *testing.T, root, out string) string {
	t.Helper()
	trimmed := strings.TrimSpace(out)
	return soh769FoldRootPaths(trimmed, soh769RootVariants(root))
}

// soh769RootVariants returns the root in the forms a JSON line carries
// it: the slash form for every non-empty root, and — only for a Windows
// root, one whose raw form carries a backslash separator or a drive
// letter (SOH-806 correction round 2, review F1) — the JSON-escaped
// backslash form the product's Windows JSON emits (deduplicated, the
// same string on POSIX when the root has no slash left to escape). A
// POSIX root keeps only its slash form: its lines never carry the
// escaped spelling, so generating that variant would let the comparison
// accept a path representation the baseline rejected. Trailing
// separators trimmed, so the root alone still matches.
func soh769RootVariants(root string) []string {
	slash := strings.ReplaceAll(filepath.ToSlash(root), "\\", "/")
	slash = strings.TrimRight(slash, "/\\")
	if slash == "" {
		return nil
	}
	if !soh769WindowsRoot(root) {
		return []string{slash}
	}
	escaped := strings.ReplaceAll(slash, "/", `\\`)
	if escaped == slash {
		return []string{slash}
	}
	return []string{slash, escaped}
}

// soh769WindowsRoot reports whether the raw root is a Windows path: it
// carries a backslash separator or a drive-letter prefix (C:\... or
// C:/...). A POSIX root — no backslash, no drive letter — carries only
// the slash form in its JSON lines.
func soh769WindowsRoot(root string) bool {
	if strings.ContainsRune(root, '\\') {
		return true
	}
	if len(root) >= 2 && root[1] == ':' {
		c := root[0]
		return ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z')
	}
	return false
}

// soh769FoldRootPaths folds the root's paths inside one raw dispatch
// line: inside a JSON string, an occurrence of one of the variants that
// ends the line, is followed by a separator or ends the string becomes
// $ROOT, and the rest of that string — the path's remaining escaped
// Windows separators — folds to slashes. Every other string and every
// byte outside the strings is copied byte for byte, escapes included.
func soh769FoldRootPaths(line string, variants []string) string {
	var b strings.Builder
	b.Grow(len(line))
	inString := false
	path := false // inside a string, past a replaced root: fold its separators
	start := -1   // index of the current string's first byte
	for i := 0; i < len(line); {
		c := line[i]
		if !inString {
			if c == '"' {
				inString = true
				start = i + 1
			}
			b.WriteByte(c)
			i++
			continue
		}
		if c == '"' {
			inString, path = false, false
			b.WriteByte(c)
			i++
			continue
		}
		if path && c == '\\' && i+1 < len(line) && line[i+1] == '\\' {
			b.WriteByte('/')
			i += 2
			continue
		}
		if !path {
			for _, v := range variants {
				if !strings.HasPrefix(line[i:], v) {
					continue
				}
				next := i + len(v)
				if next < len(line) && line[next] != '/' && line[next] != '\\' && line[next] != '"' {
					continue // a sibling continues the root's name
				}
				// A root-only match — the whole string is the root and at
				// most one trailing separator — consumes that separator
				// (SOH-843): "<root>/" and "<root>" fold alike whether the
				// fixture root was spelled with a trailing separator or not,
				// POSIX and drive roots included. A match after a prefix
				// keeps the baseline fold (review F1).
				if i != start {
					// not a root-only string: no consumption
				} else if next+1 < len(line) && line[next] == '/' && line[next+1] == '"' {
					next++
				} else if next+2 < len(line) && line[next] == '\\' && line[next+1] == '\\' && line[next+2] == '"' {
					next += 2
				}
				b.WriteString("$ROOT")
				path = true
				i = next
				break
			}
			if path {
				continue
			}
		}
		if c == '\\' && i+1 < len(line) {
			b.WriteString(line[i : i+2]) // any other escape pair stays
			i += 2
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// soh769RequireLine fails unless the normalized stdout is exactly want.
func soh769RequireLine(t *testing.T, root, out, want, path string) {
	t.Helper()
	if got := soh769Normalize(t, root, out); got != want {
		t.Fatalf("%s JSON line=%s, want %s", path, got, want)
	}
}

// TestSoh769NormalizeKeepsScalarSpelling is the F1.1 guard (SOH-806
// correction round): the comparison is byte for byte outside the root's
// path strings, so a line whose number differs from the golden only in
// spelling — 2.0, 2e0 or 2.00 for the golden's 2 — does not normalize to
// the golden and fails the comparison soh769RequireLine makes.
func TestSoh769NormalizeKeepsScalarSpelling(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fixture root")
	line := `{"wait_status":"done","agent":"worker","env":2,"report":"` + filepath.ToSlash(root) + `/state/ws/reports/w.md"}`
	want := `{"wait_status":"done","agent":"worker","env":2,"report":"$ROOT/state/ws/reports/w.md"}`
	if got := soh769Normalize(t, root, line); got != want {
		t.Fatalf("normalized=%s, want %s", got, want)
	}
	for _, spelling := range []string{"2.0", "2e0", "2.00"} {
		variant := strings.Replace(line, `"env":2,`, `"env":`+spelling+`,`, 1)
		if variant == line {
			t.Fatalf("the fixture never carried the env scalar: %s", line)
		}
		if got := soh769Normalize(t, root, variant); got == want {
			t.Fatalf("env %s equalized the golden's 2: %s", spelling, got)
		}
	}
}

// TestSoh769NormalizeRootBoundary is the F1.2 guard: the root alone and
// the root as a path prefix both become $ROOT (the baseline replaced
// both), and a sibling whose name merely starts with the root's stays
// byte for byte.
func TestSoh769NormalizeRootBoundary(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	slash := filepath.ToSlash(root)
	for _, tc := range []struct{ name, in, want string }{
		{
			name: "root alone",
			in:   `{"report":"` + slash + `"}`,
			want: `{"report":"$ROOT"}`,
		},
		{
			name: "root as prefix",
			in:   `{"report":"` + slash + `/state/ws/reports/w.md"}`,
			want: `{"report":"$ROOT/state/ws/reports/w.md"}`,
		},
		{
			name: "root twice on one line",
			in:   `{"report":"` + slash + `/a.md","duplicate_of":"` + slash + `/b.md"}`,
			want: `{"report":"$ROOT/a.md","duplicate_of":"$ROOT/b.md"}`,
		},
		{
			name: "sibling directory",
			in:   `{"report":"` + slash + `2/state/w.md"}`,
			want: `{"report":"` + slash + `2/state/w.md"}`,
		},
		{
			name: "sibling name",
			in:   `{"report":"` + slash + `rootx.md"}`,
			want: `{"report":"` + slash + `rootx.md"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := soh769Normalize(t, root, tc.in); got != tc.want {
				t.Fatalf("normalized=%s, want %s", got, tc.want)
			}
		})
	}
}

// TestSoh769NormalizeEscapedBackslashVariantsStayWindowsOnly is the F1
// guard (SOH-806 correction round 2): the JSON-escaped backslash root
// variant exists only for a Windows root. On a POSIX root the escaped
// spelling of a child path (F1.1) and of the root alone (F1.2) is not
// the fixture root's JSON form, so it stays byte for byte — the
// baseline's raw replacement left it unchanged — while a Windows root's
// escaped child still folds (F1.3). F1.4 covers the boundary roots:
// `/` folds nothing, a trailing-separator root behaves as its kind says,
// and the drive root `C:\` folds its escaped children. The last call
// goes through soh769RequireLine, the golden consumer the review's probe
// showed accepting $ROOT/state for the escaped POSIX line.
func TestSoh769NormalizeEscapedBackslashVariantsStayWindowsOnly(t *testing.T) {
	const posixRoot = "/tmp/root"
	for _, tc := range []struct{ name, root, in, want string }{
		{
			name: "F1.1 posix escaped child stays",
			root: posixRoot,
			in:   `{"report":"\\tmp\\root\\state"}`,
			want: `{"report":"\\tmp\\root\\state"}`,
		},
		{
			name: "F1.2 posix escaped root alone stays",
			root: posixRoot,
			in:   `{"report":"\\tmp\\root"}`,
			want: `{"report":"\\tmp\\root"}`,
		},
		{
			name: "F1.1 control posix plain child folds",
			root: posixRoot,
			in:   `{"report":"/tmp/root/state"}`,
			want: `{"report":"$ROOT/state"}`,
		},
		{
			name: "F1.3 windows escaped child folds",
			root: `C:\x`,
			in:   `{"report":"C:\\x\\state"}`,
			want: `{"report":"$ROOT/state"}`,
		},
		{
			name: "F1.4 root / folds nothing",
			root: `/`,
			in:   `{"report":"/tmp/x"}`,
			want: `{"report":"/tmp/x"}`,
		},
		{
			name: "F1.4 posix trailing separator root folds its slash child",
			root: "/tmp/root/",
			in:   `{"report":"/tmp/root/state"}`,
			want: `{"report":"$ROOT/state"}`,
		},
		{
			name: "F1.4 posix trailing separator root keeps escaped child",
			root: "/tmp/root/",
			in:   `{"report":"\\tmp\\root\\state"}`,
			want: `{"report":"\\tmp\\root\\state"}`,
		},
		{
			name: "F1.4 windows trailing separator root folds escaped child",
			root: `C:\x\`,
			in:   `{"report":"C:\\x\\state"}`,
			want: `{"report":"$ROOT/state"}`,
		},
		{
			// The drive root's only variant is the trimmed "C:"; the
			// escaped form's trailing separator pair folds like any
			// other separator inside a root path.
			name: "F1.4 drive root C:\\ folds escaped child",
			root: `C:\`,
			in:   `{"report":"C:\\x"}`,
			want: `{"report":"$ROOT/x"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := soh769Normalize(t, tc.root, tc.in); got != tc.want {
				t.Fatalf("normalized=%s, want %s", got, tc.want)
			}
		})
	}
	soh769RequireLine(t, posixRoot, `{"report":"\\tmp\\root\\state"}`, `{"report":"\\tmp\\root\\state"}`, "escaped POSIX root stays")
}

// TestSoh769RootVariantsPerKind is the E2 sweep: every variant the
// normalizer can generate, the root kind that justifies it and the input
// line that justifies generating it. The slash variant belongs to every
// non-empty root; the escaped-backslash variant to a Windows root only;
// a root that trims to empty generates none. Each row's input runs
// through soh769Normalize, and a wrong-kind generation fails this table
// or the behavioral guards TestSoh769NormalizeRootBoundary and
// TestSoh769NormalizeFoldsWindowsSeparators.
func TestSoh769RootVariantsPerKind(t *testing.T) {
	for _, tc := range []struct {
		name     string
		root     string
		variants []string
		in       string
		want     string
	}{
		{
			name:     "posix root keeps the slash form only",
			root:     "/tmp/fixture root",
			variants: []string{"/tmp/fixture root"},
			in:       `{"report":"/tmp/fixture root/state"}`,
			want:     `{"report":"$ROOT/state"}`,
		},
		{
			name: "windows root carries the slash and escaped forms",
			root: `C:\Users\w\AppData\Local\Temp\soh806\fixture root`,
			variants: []string{
				"C:/Users/w/AppData/Local/Temp/soh806/fixture root",
				`C:\\Users\\w\\AppData\\Local\\Temp\\soh806\\fixture root`,
			},
			in:   `{"report":"C:\\Users\\w\\AppData\\Local\\Temp\\soh806\\fixture root\\state"}`,
			want: `{"report":"$ROOT/state"}`,
		},
		{
			name:     "root / trims to empty and generates none",
			root:     `/`,
			variants: nil,
			in:       `{"report":"/tmp/x"}`,
			want:     `{"report":"/tmp/x"}`,
		},
		{
			name:     "drive root C:\\ keeps one form, the escaped identical",
			root:     `C:\`,
			variants: []string{"C:"},
			in:       `{"report":"C:\\x"}`,
			want:     `{"report":"$ROOT/x"}`,
		},
		{
			name:     "slash drive-letter root is windows by the drive letter",
			root:     "C:/x",
			variants: []string{"C:/x", `C:\\x`},
			in:       `{"report":"C:\\x\\state"}`,
			want:     `{"report":"$ROOT/state"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := soh769RootVariants(tc.root); !reflect.DeepEqual(got, tc.variants) {
				t.Fatalf("variants=%q, want %q", got, tc.variants)
			}
			if got := soh769Normalize(t, tc.root, tc.in); got != tc.want {
				t.Fatalf("normalized=%s, want %s", got, tc.want)
			}
		})
	}
}

// TestSoh769NormalizeFoldsWindowsSeparators is the F1.3 guard: a
// Windows fixture root and the product's JSON-escaped backslash paths
// fold to the goldens' slash form on any host — the root alone included
// — while a backslash sibling of the root keeps its own name and an
// escaped backslash outside a root path stays byte for byte.
func TestSoh769NormalizeFoldsWindowsSeparators(t *testing.T) {
	root := `C:\Users\w\AppData\Local\Temp\soh806\fixture root`
	escaped := `C:\\Users\\w\\AppData\\Local\\Temp\\soh806\\fixture root`
	for _, tc := range []struct{ name, in, want string }{
		{
			name: "backslash child path",
			in:   `{"report":"` + escaped + `\\state\\ws\\reports\\w.md"}`,
			want: `{"report":"$ROOT/state/ws/reports/w.md"}`,
		},
		{
			name: "backslash root alone",
			in:   `{"report":"` + escaped + `"}`,
			want: `{"report":"$ROOT"}`,
		},
		{
			name: "backslash sibling keeps its bytes",
			in:   `{"report":"` + escaped + `2\\state\\w.md"}`,
			want: `{"report":"` + escaped + `2\\state\\w.md"}`,
		},
		{
			name: "escapes outside a root path stay",
			in:   `{"raw":"a\\b","report":"` + escaped + `/x.md","note":"say \"hi\""}`,
			want: `{"raw":"a\\b","report":"$ROOT/x.md","note":"say \"hi\""}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := soh769Normalize(t, root, tc.in); got != tc.want {
				t.Fatalf("normalized=%s, want %s", got, tc.want)
			}
		})
	}
}

// TestSoh769NormalizeRootTrailingSeparator is the SOH-843 guard: a root
// spelled with or without a trailing separator folds the root alone, with
// or without the separator, to the same $ROOT, for a POSIX root, a C:\
// drive root and a C:/ drive root; a child path keeps its separator.
func TestSoh769NormalizeRootTrailingSeparator(t *testing.T) {
	for _, tc := range []struct{ name, root, in, want string }{
		{"posix root with separator, line with separator", "/tmp/root/", `{"r":"/tmp/root/"}`, `{"r":"$ROOT"}`},
		{"posix root with separator, line without", "/tmp/root/", `{"r":"/tmp/root"}`, `{"r":"$ROOT"}`},
		{"posix root without separator, line with separator", "/tmp/root", `{"r":"/tmp/root/"}`, `{"r":"$ROOT"}`},
		{"posix root without separator, line without", "/tmp/root", `{"r":"/tmp/root"}`, `{"r":"$ROOT"}`},
		{"posix child path keeps its separator", "/tmp/root/", `{"r":"/tmp/root/a.md"}`, `{"r":"$ROOT/a.md"}`},
		{"backslash drive root alone, escaped separator", `C:\`, `{"r":"C:\\"}`, `{"r":"$ROOT"}`},
		{"backslash drive root alone, no separator", `C:\`, `{"r":"C:"}`, `{"r":"$ROOT"}`},
		{"slash drive root alone, separator", "C:/", `{"r":"C:/"}`, `{"r":"$ROOT"}`},
		{"slash drive root alone, no separator", "C:/", `{"r":"C:"}`, `{"r":"$ROOT"}`},
		{"drive child path", `C:\`, `{"r":"C:\\a\\b.md"}`, `{"r":"$ROOT/a/b.md"}`},
		{"prefixed posix match keeps its separator", "/tmp/root", `{"r":"/prefix/tmp/root/"}`, `{"r":"/prefix$ROOT/"}`},
		{"prefixed drive match keeps its separator", "C:/", `{"r":"x/C:/"}`, `{"r":"x/$ROOT/"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := soh769FoldRootPaths(tc.in, soh769RootVariants(tc.root)); got != tc.want {
				t.Fatalf("root %q: folded %s, want %s", tc.root, got, tc.want)
			}
		})
	}
}

// soh769HeldFixture installs the held composition clock over a fresh
// arrival fixture so the composed stamp is the golden's.
func soh769HeldFixture(t *testing.T, f *dispatchArrivalFixture) {
	t.Helper()
	holdComposedStampSecond(t, filepath.Join(f.state, "ws"), pinnedFixtureEpoch)
}

// TestSoh769FormatConciseSubmittedNoWait covers the sent-with---no-wait
// emitter: the concise line is exactly {agent, wait_status, report} and
// drops role, kind, composed_prompt, task_report, report_exists and
// auto_approved; the detailed control is the baseline golden byte for byte.
func TestSoh769FormatConciseSubmittedNoWait(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	want := `{"agent":"worker","wait_status":"submitted","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise submitted")
	for _, dropped := range []string{"role", "kind", "composed_prompt", "task_report", "report_exists", "auto_approved"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise submitted JSON carries %s: %s", dropped, out)
		}
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldSubmitted, "detailed submitted")
}

// TestSoh769DetailedIsDefault proves the default and the explicit
// --format detailed produce the same dispatch output on the submitted path.
func TestSoh769DetailedIsDefault(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f)
	code, plain, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, plain, stderr)
	}

	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f2)
	code, explicit, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, explicit, stderr)
	}

	// The two fixtures have their own roots; the comparison is byte for byte
	// modulo the root each line carries.
	if got, want := soh769Normalize(t, f.root, plain), soh769Normalize(t, f2.root, explicit); got != want {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", got, want)
	}
}

// TestSoh769FormatConciseWaitedDone covers the waited-and-done emitter: the
// concise line keeps the report's verdict, the effective verdict and
// findings and drops severity and env; the detailed control is the baseline
// golden.
func TestSoh769FormatConciseWaitedDone(t *testing.T) {
	run := func(t *testing.T, format string) (string, string, string) {
		t.Helper()
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		soh769HeldFixture(t, f)
		previous := dispatchWaitFor
		dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeout float64, any bool, cwd string) int {
			raw, err := os.ReadFile(filepath.Join(sd, "last-report-worker"))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{strings.TrimSpace(string(raw))} {
				if err := os.WriteFile(p, []byte("findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n- [env] no ports; host: go test ./...\n- [env] no Windows; host: Windows CI\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			return previous(agents, sd, ctx, env, timeout, any, cwd)
		}
		t.Cleanup(func() { dispatchWaitFor = previous })
		args := []string{"worker", f.brief, "--timeout", "15000"}
		if format != "" {
			args = append(args, "--format", format)
		}
		code, out, stderr := f.run(t, args...)
		if code != 0 {
			t.Fatalf("format=%q code=%d out=%s stderr=%s", format, code, out, stderr)
		}
		return f.root, out, stderr
	}

	root, out, _ := run(t, "concise")
	want := `{"agent":"worker","wait_status":"done","report":"` + soh769Report + `","verdict":"pass","verdict_effective":"pass","findings":0}`
	soh769RequireLine(t, root, out, want, "concise done")
	for _, dropped := range []string{"severity", "env", "role", "kind", "composed_prompt", "task_report"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise done JSON carries %s: %s", dropped, out)
		}
	}

	root, detailed, _ := run(t, "detailed")
	soh769RequireLine(t, root, detailed, soh769GoldDone, "detailed done")
}

// TestSoh769FormatConciseDuplicate covers the duplicate emitter: the
// concise line is {agent, wait_status, report} and drops duplicate_of; the
// detailed control is the baseline golden byte for byte.
func TestSoh769FormatConciseDuplicate(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_WAIT_POLL_MS"] = "50"
	soh769HeldFixture(t, f)
	firstDispatch(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "duplicate" {
		t.Fatalf("wait_status=%s, want duplicate (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"duplicate","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise duplicate")
	if strings.Contains(out, "duplicate_of") {
		t.Fatalf("concise duplicate JSON carries duplicate_of: %s", out)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_WAIT_POLL_MS"] = "50"
	soh769HeldFixture(t, f2)
	firstDispatch(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldDuplicate, "detailed duplicate")
}

// TestSoh769FormatConciseNotReceived covers the not-received emitter: the
// receipt exits 15; the concise line is {agent, wait_status, report}; the
// detailed control is the baseline golden byte for byte.
func TestSoh769FormatConciseNotReceived(t *testing.T) {
	f := newDispatchArrivalFixture(t, "working", 5, 5, "old prompt from another dispatch\n", "0")
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "not-received" {
		t.Fatalf("wait_status=%s, want not-received (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"not-received","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise not-received")
	for _, dropped := range []string{"role", "kind", "composed_prompt", "task_report", "report_exists"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise not-received JSON carries %s: %s", dropped, out)
		}
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "working", 5, 5, "old prompt from another dispatch\n", "0")
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldNotRecv, "detailed not-received")
}

// TestSoh769FormatConciseBlocked covers the codex-hooks-review blocked
// emitter: the receipt exits 7; the concise line is {agent, wait_status,
// report} and drops cause; the detailed control is the baseline golden.
func TestSoh769FormatConciseBlocked(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0", fakecli.Rule{Argv: dispatchVisibleRead, Stdout: dispatchHooksMenuScreen})
	f.env["SOHO_HOOKS_REVIEW"] = "block"
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 7 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "blocked" {
		t.Fatalf("wait_status=%s, want blocked (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"blocked","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise blocked")
	if strings.Contains(out, "codex-hooks-review") {
		t.Fatalf("concise blocked JSON carries cause: %s", out)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0", fakecli.Rule{Argv: dispatchVisibleRead, Stdout: dispatchHooksMenuScreen})
	f2.env["SOHO_HOOKS_REVIEW"] = "block"
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 7 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldBlocked, "detailed blocked")
}

// TestSoh769FormatConciseWriteError covers the write-error emitter: the
// refused-transport receipt exits 4; the concise line is {agent,
// wait_status, report} and drops raw; the detailed control is the baseline
// golden byte for byte.
func TestSoh769FormatConciseWriteError(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	refuseDispatchTransport(t, f)
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "error" {
		t.Fatalf("wait_status=%s, want error (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"error","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise write-error")
	if strings.Contains(out, "uncertain transport failure") {
		t.Fatalf("concise write-error JSON carries raw: %s", out)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	refuseDispatchTransport(t, f2)
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldWriteErr, "detailed write-error")
}

// TestSoh769RefusesInvalidFormat proves an invalid --format exits 2 with the
// fixed message before any effect: no task file, no composed brief and no
// transport send.
func TestSoh769RefusesInvalidFormat(t *testing.T) {
	for _, value := range []string{"banana", ""} {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		code, out, errText := f.run(t, "worker", f.brief, "--format", value)
		if code != 2 {
			t.Fatalf("--format %q: exit=%d out=%s stderr=%s, want 2", value, code, out, errText)
		}
		if !strings.Contains(errText, "--format must be concise or detailed") {
			t.Fatalf("--format %q: stderr=%q lacks the fixed cause", value, errText)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "task-worker")); !os.IsNotExist(err) {
			t.Fatalf("--format %q: the refusal still wrote a task file: %v", value, err)
		}
		entries, err := os.ReadDir(filepath.Join(f.state, "ws", "briefs"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "worker-") && strings.HasSuffix(e.Name(), ".md") {
				t.Fatalf("--format %q: the refusal still composed a brief: %s", value, e.Name())
			}
		}
		if got := soh769PromptCalls(t, f); got != 0 {
			t.Fatalf("--format %q: the dispatch reached the transport before refusing: %d prompt calls", value, got)
		}
	}
	// A missing value refuses the same way, before any effect.
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	code, out, errText := f.run(t, "worker", f.brief, "--format")
	if code != 2 || !strings.Contains(errText, "--format expects a value") {
		t.Fatalf("--format without a value: exit=%d out=%s stderr=%s, want 2", code, out, errText)
	}
	if got := soh769PromptCalls(t, f); got != 0 {
		t.Fatalf("--format without a value reached the transport: %d prompt calls", got)
	}
}

// soh769PromptCalls counts the fixture's prompt calls; a refusal before any
// transport call leaves no call log at all, which is zero calls.
func soh769PromptCalls(t *testing.T, f *dispatchArrivalFixture) int {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) || strings.Contains(err.Error(), "no such file") {
			return 0
		}
		t.Fatal(err)
	}
	return countDispatchCalls(calls, "prompt")
}

// TestSoh769ConciseProjection pins the writer's projection rules: the
// fixed key order, verdict/findings/warnings kept only when present and
// non-empty, findings 0 kept as a number, and the zero and detailed writers
// returning the object unchanged (detailed byte identity lives here).
func TestSoh769ConciseProjection(t *testing.T) {
	detailed := jsonjs.O("wait_status", "done", "agent", "w", "role", "r", "kind", "k", "report", "/r.md", "composed_prompt", "/c.md", "verdict", "pass", "findings", float64(2), "severity", jsonjs.O("P0", 0), "env", float64(1))
	got := jsonjs.Stringify(conciseDispatchObject(detailed))
	if want := `{"agent":"w","wait_status":"done","report":"/r.md","verdict":"pass","findings":2}`; got != want {
		t.Fatalf("projection=%s, want %s", got, want)
	}
	// findings 0 is present and not empty: it stays.
	zero := jsonjs.O("agent", "w", "wait_status", "done", "report", "/r.md", "verdict", "pass", "findings", float64(0))
	if got := jsonjs.Stringify(conciseDispatchObject(zero)); got != `{"agent":"w","wait_status":"done","report":"/r.md","verdict":"pass","findings":0}` {
		t.Fatalf("findings-0 projection=%s, want the field kept", got)
	}
	// verdict_effective and partial stay right after verdict when present
	// and non-empty (SOH-769 correction decision 5): a concise reader never
	// sees a pass the detailed line's effective verdict contradicts.
	effective := jsonjs.O("agent", "w", "wait_status", "done", "report", "/r.md", "verdict", "pass", "verdict_effective", "fail", "partial", float64(1), "findings", float64(0))
	if got := jsonjs.Stringify(conciseDispatchObject(effective)); got != `{"agent":"w","wait_status":"done","report":"/r.md","verdict":"pass","verdict_effective":"fail","partial":1,"findings":0}` {
		t.Fatalf("effective projection=%s, want verdict_effective and partial kept after verdict", got)
	}
	// warnings kept only when present and non-empty.
	warned := jsonjs.O("agent", "w", "wait_status", "done", "report", "/r.md", "warnings", []any{"one warning"})
	if got := jsonjs.Stringify(conciseDispatchObject(warned)); got != `{"agent":"w","wait_status":"done","report":"/r.md","warnings":["one warning"]}` {
		t.Fatalf("warnings projection=%s, want the field kept", got)
	}
	for name, empty := range map[string]any{
		"nil":            nil,
		"string":         "",
		"empty []any":    []any{},
		"empty []string": []string{},
	} {
		obj := jsonjs.O("agent", "w", "wait_status", "done", "report", "/r.md", "verdict", empty, "verdict_effective", empty, "partial", empty, "findings", empty, "warnings", empty)
		if got := jsonjs.Stringify(conciseDispatchObject(obj)); got != `{"agent":"w","wait_status":"done","report":"/r.md"}` {
			t.Fatalf("empty %s projection=%s, want every empty field omitted", name, got)
		}
	}
	// The zero writer (no --format) and the explicit detailed writer return
	// the object unchanged: detailed byte identity lives here.
	out := jsonjs.O("wait_status", "submitted", "agent", "w", "role", "r", "report", "/r.md")
	if w := (dispatchWriter{}); w.object(out) != out {
		t.Fatal("the zero writer changed the detailed object")
	}
	if w := (dispatchWriter{format: "detailed"}); w.object(out) != out {
		t.Fatal("the detailed writer changed the object")
	}
	if w := (dispatchWriter{format: "concise"}); jsonjs.Stringify(w.object(out)) != `{"agent":"w","wait_status":"submitted","report":"/r.md"}` {
		t.Fatalf("the concise writer dropped or reordered fields: %s", jsonjs.Stringify(w.object(out)))
	}
}

// TestSoh769CompactPiFailureFormat covers the compact-stage Pi failure
// receipt emitter: the detailed line is the compact resultJSON byte for
// byte; the concise line is the receipt's own mapping {agent, wait_status}
// with the compact status carried as wait_status; a line that does not
// parse as an object stays byte-identical under every format.
func TestSoh769CompactPiFailureFormat(t *testing.T) {
	capture := func(line string, w dispatchWriter) string {
		old := platform.Stdout
		var buf bytes.Buffer
		platform.Stdout = &buf
		defer func() { platform.Stdout = old }()
		emitCompactPiFailure(line, w)
		return buf.String()
	}
	line := `{"agent":"worker","kind":"pi","status":"failed","elapsed_ms":123}`
	if got := capture(line, dispatchWriter{}); got != line+"\n" {
		t.Fatalf("detailed compact failure=%q, want the byte-identical line %q", got, line)
	}
	if got := capture(line, dispatchWriter{format: "detailed"}); got != line+"\n" {
		t.Fatalf("explicit detailed compact failure=%q, want the byte-identical line %q", got, line)
	}
	if got, want := capture(line, dispatchWriter{format: "concise"}), "{\"agent\":\"worker\",\"wait_status\":\"failed\"}\n"; got != want {
		t.Fatalf("concise compact failure=%q, want %q", got, want)
	}
	// A line that does not parse as an object passes through unchanged.
	for _, raw := range []string{"not json", "[1,2]"} {
		if got := capture(raw, dispatchWriter{format: "concise"}); got != raw+"\n" {
			t.Fatalf("concise non-object compact failure=%q, want the byte-identical line %q", got, raw)
		}
	}
}

// soh769DoneReport is the held report text the waited emitters' stub writes:
// a pass verdict with no findings and two env limitations, the shape the
// done goldens carry.
const soh769DoneReport = "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n- [env] no ports; host: go test ./...\n- [env] no Windows; host: Windows CI\n"

// soh769StubWaitedDone replaces dispatchWaitFor with a stub that writes the
// held done report at the last-report pointer's path and then runs the real
// wait, as TestSoh769FormatConciseWaitedDone does.
func soh769StubWaitedDone(t *testing.T, report string) {
	t.Helper()
	previous := dispatchWaitFor
	dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeoutMs float64, anyDone bool, cwd string) int {
		raw, err := os.ReadFile(filepath.Join(sd, "last-report-worker"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{strings.TrimSpace(string(raw))} {
			if err := os.WriteFile(p, []byte(report), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return previous(agents, sd, ctx, env, timeoutMs, anyDone, cwd)
	}
	t.Cleanup(func() { dispatchWaitFor = previous })
}

// TestSoh769FormatConciseWaitedDuplicate covers the duplicate emitter with
// the default wait: a duplicate dispatched without --no-wait waits on the
// task's current report and merges the wait's result (the review's mutant
// M1 site). The concise line is the wait's status, the report and the
// verdict fields, and drops duplicate_of, role, kind and the wait's other
// fields; the detailed control keeps the full merge. The writer now reaches
// this seam as a required parameter, so the emit path cannot compile with
// the detailed default the variadic tail allowed.
func TestSoh769FormatConciseWaitedDuplicate(t *testing.T) {
	run := func(t *testing.T, format string) (string, string) {
		t.Helper()
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_WAIT_POLL_MS"] = "50"
		soh769HeldFixture(t, f)
		firstDispatch(t, f)
		soh769StubWaitedDone(t, soh769DoneReport)
		code, out, stderr := f.run(t, "worker", f.brief, "--timeout", "15000", "--format", format)
		if code != 0 {
			t.Fatalf("format=%q code=%d out=%s stderr=%s", format, code, out, stderr)
		}
		return f.root, out
	}

	root, out := run(t, "concise")
	want := `{"agent":"worker","wait_status":"done","report":"` + soh769Report + `","verdict":"pass","verdict_effective":"pass","findings":0}`
	soh769RequireLine(t, root, out, want, "concise waited duplicate")
	for _, dropped := range []string{"duplicate_of", "role", "kind", "composed_prompt", "task_report", "severity", "env"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise waited duplicate JSON carries %s: %s", dropped, out)
		}
	}

	_, detailed := run(t, "detailed")
	for _, kept := range []string{`"wait_status":"done"`, `"duplicate_of"`, `"role":"implementer"`, `"kind":"codex"`, `"verdict_effective":"pass"`, `"severity"`} {
		if !strings.Contains(detailed, kept) {
			t.Fatalf("detailed waited duplicate lacks %s: %s", kept, detailed)
		}
	}
}

// TestSoh769FormatConciseReadOnlyRefusal covers the read-only/edit refusal
// emitter under --no-wait (the review's mutant M2 site): the concise line
// is {agent, wait_status, report} — the refusal happens before the report,
// composed prompt and task pointer exist, so report stays present and empty
// and the other path fields drop — and the detailed control keeps the
// machine-readable cause and the remedy text.
func TestSoh769FormatConciseReadOnlyRefusal(t *testing.T) {
	run := func(t *testing.T, format string) (int, string, string) {
		t.Helper()
		f := roleDispatchFixture(t)
		writeRoleFixture(t, f.brief, "Type: ui\n# Owned files\n- app.go\n")
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--role", "reviewer", "--format", format)
		return code, out, stderr
	}
	code, out, stderr := run(t, "concise")
	if code != 2 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "error" {
		t.Fatalf("wait_status=%s, want error (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"error","report":""}`
	soh769RequireLine(t, t.TempDir(), out, want, "concise read-only refusal")
	for _, dropped := range []string{"read-only-edit-conflict", "raw", "role", "kind", "composed_prompt", "task_report", "report_exists"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise read-only refusal JSON carries %s: %s", dropped, out)
		}
	}

	_, detailed, _ := run(t, "detailed")
	for _, kept := range []string{`"wait_status":"error"`, `"cause":"read-only-edit-conflict"`, `"role":"reviewer"`, `"raw"`} {
		if !strings.Contains(detailed, kept) {
			t.Fatalf("detailed read-only refusal lacks %s: %s", kept, detailed)
		}
	}
}

// TestSoh769FormatConciseLanelessRefusal covers the laneless refusal emitter
// under --no-wait (the review's mutant M3 site): the concise line is
// {agent, wait_status, report} with the empty report, and the detailed
// control keeps the stable cause and the failed role.
func TestSoh769FormatConciseLanelessRefusal(t *testing.T) {
	run := func(t *testing.T, format string) (int, string, string) {
		t.Helper()
		f := laneConfDispatchFixture(t, "lane.build.roles=implementer\n")
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", format)
		return code, out, stderr
	}
	code, out, stderr := run(t, "concise")
	if code != 3 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "error" {
		t.Fatalf("wait_status=%s, want error (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"error","report":""}`
	soh769RequireLine(t, t.TempDir(), out, want, "concise laneless refusal")
	for _, dropped := range []string{"role-without-lane", "raw", "role", "kind", "composed_prompt", "task_report", "report_exists"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise laneless refusal JSON carries %s: %s", dropped, out)
		}
	}

	_, detailed, _ := run(t, "detailed")
	for _, kept := range []string{`"wait_status":"error"`, `"cause":"role-without-lane"`, `"role":"scouter"`, `"raw"`} {
		if !strings.Contains(detailed, kept) {
			t.Fatalf("detailed laneless refusal lacks %s: %s", kept, detailed)
		}
	}
}

// TestSoh769FormatConciseAgyStartupRefusal covers both agy startup refusal
// sites (the review's mutant M4): the initial preflight site, before any
// task state or brief artifact, and the after-claim site inside
// refuseAgyLogin. Both end through dispatchStartupRefusal and emit the
// blocked receipt through the run's writer: the preflight concise line is
// {agent, wait_status, report} with the empty report — the refusal leaves
// the composed prompt, report and task report empty — and the after-claim
// line carries the report path the dispatch had already pointed at; the
// detailed controls keep the startup cause and evidence.
func TestSoh769FormatConciseAgyStartupRefusal(t *testing.T) {
	const login = "Welcome to the Antigravity CLI. You are currently not signed in.\nSelect login method:\n> 1. Google OAuth\n"
	const ready = "Agy ready\n❯ "
	readVisible := []string{"agent", "read", "worker", "--source", "visible"}
	agyRoster := func(t *testing.T, f *dispatchArrivalFixture) {
		t.Helper()
		roster := "worker\tw0test:p0a\tagy\timplementer\tgoogle\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
		if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	newAgyFixture := func(t *testing.T, blockAt int) *dispatchArrivalFixture {
		t.Helper()
		rules := []fakecli.Rule{}
		if blockAt > 0 {
			rules = append(rules, fakecli.Rule{Argv: readVisible, Call: blockAt, Stdout: login})
		}
		rules = append(rules, fakecli.Rule{Argv: readVisible, Stdout: login + ready})
		f := newDispatchArrivalFixture(t, "idle", 1, 1, "", "0", rules...)
		agyRoster(t, f)
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		soh769HeldFixture(t, f)
		return f
	}
	args := func(f *dispatchArrivalFixture, format, flag string) []string {
		base := []string{"worker", f.brief, "--no-wait"}
		if flag != "" {
			base = append(base, flag)
		}
		return append(base, "--format", format)
	}

	t.Run("preflight", func(t *testing.T) {
		f := newAgyFixture(t, 1)
		code, out, stderr := f.run(t, args(f, "concise", "")...)
		if code != 7 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
		}
		if got := dispatchOutputStatus(t, out); got != "blocked" {
			t.Fatalf("wait_status=%s, want blocked (out=%s)", got, out)
		}
		want := `{"agent":"worker","wait_status":"blocked","report":""}`
		soh769RequireLine(t, f.root, out, want, "concise agy preflight refusal")
		// The preflight refusal writes no brief artifact and sends nothing.
		entries, err := os.ReadDir(filepath.Join(f.state, "ws", "briefs"))
		if err != nil || len(entries) != 0 {
			t.Fatalf("the preflight refusal wrote brief artifacts: %v %v", entries, err)
		}
		if got := soh769PromptCalls(t, f); got != 0 {
			t.Fatalf("the preflight refusal reached the transport: %d prompt calls", got)
		}

		f2 := newAgyFixture(t, 1)
		code, detailed, stderr := f2.run(t, args(f2, "detailed", "")...)
		if code != 7 {
			t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
		}
		for _, kept := range []string{`"wait_status":"blocked"`, `"cause":"agy-startup-sign-in-required"`, `"startup_evidence":{"state":"idle","reason":"sign-in-required","source":"visible"}`} {
			if !strings.Contains(detailed, kept) {
				t.Fatalf("detailed agy preflight refusal lacks %s: %s", kept, detailed)
			}
		}
	})

	t.Run("after claim", func(t *testing.T) {
		// The preflight read passes; the recheck after the claim sees the
		// login selector (the TestDispatchAgyLoginAdmission "after claim"
		// shape: --queue, the second visible read blocking, no prompt).
		f := newAgyFixture(t, 2)
		code, out, stderr := f.run(t, args(f, "concise", "--queue")...)
		if code != 7 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
		}
		if got := dispatchOutputStatus(t, out); got != "blocked" {
			t.Fatalf("wait_status=%s, want blocked (out=%s)", got, out)
		}
		want := `{"agent":"worker","wait_status":"blocked","report":"` + soh769Report + `"}`
		soh769RequireLine(t, f.root, out, want, "concise agy after-claim refusal")
		if got := soh769PromptCalls(t, f); got != 0 {
			t.Fatalf("the after-claim refusal sent the prompt: %d prompt calls", got)
		}

		f2 := newAgyFixture(t, 2)
		code, detailed, stderr := f2.run(t, args(f2, "detailed", "--queue")...)
		if code != 7 {
			t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
		}
		for _, kept := range []string{`"wait_status":"blocked"`, `"cause":"agy-startup-sign-in-required"`, `"startup_evidence"`} {
			if !strings.Contains(detailed, kept) {
				t.Fatalf("detailed agy after-claim refusal lacks %s: %s", kept, detailed)
			}
		}
	})
}

// TestSoh769FormatConciseProviderStop covers the provider-stop emitter
// (providerStopResult, the review's mutant M5 site): the send is accepted
// but the arrival never proves, and the visible screen carries a provider
// stop the startup detection names — the dispatch exits 14 with the
// provider-error receipt. The concise line is {agent, wait_status, report}:
// the lane, model and cause fields drop, and the report is the one the
// dispatch created. The detailed control keeps them.
func TestSoh769FormatConciseProviderStop(t *testing.T) {
	const plan = "Error: Model unavailable on Plus"
	tc := r11Case{
		initial:  plan + "\nError: The response stopped arriving.",
		mode:     "idle",
		check:    "1",
		exit:     14,
		status:   "provider-error",
		cause:    plan,
		plusPlan: true,
	}
	f := newR11Fixture(t, tc)
	code, out, stderr := f.run(t, "worker", f.brief, "--timeout", "3000", "--format", "concise")
	if code != 14 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "provider-error" {
		t.Fatalf("wait_status=%s, want provider-error (out=%s)", got, out)
	}
	if strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Fatalf("the provider stop printed more than one line: %q", out)
	}
	value, err := jsonjs.Parse([]byte(strings.TrimSpace(out)))
	if err != nil {
		t.Fatalf("dispatch JSON parse: %v (out=%s)", err, out)
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("dispatch JSON has type %T", value)
	}
	if keys := obj.Keys(); len(keys) != 3 || keys[0] != "agent" || keys[1] != "wait_status" || keys[2] != "report" {
		t.Fatalf("concise provider stop keys=%v, want [agent wait_status report]", keys)
	}
	if agent, _ := obj.Get("agent"); agent != "worker" {
		t.Fatalf("agent=%v, want worker", agent)
	}
	report, _ := obj.Get("report")
	reportPath, _ := report.(string)
	if reportPath == "" {
		t.Fatalf("the concise provider stop dropped the report: %s", out)
	}
	// The report is the one the dispatch created for this worker.
	lastReport, err := os.ReadFile(filepath.Join(f.state, "ws", "last-report-worker"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := reportPath, strings.TrimSpace(string(lastReport)); got != want {
		t.Fatalf("report=%q, want the last-report pointer's %q", got, want)
	}

	f2 := newR11Fixture(t, tc)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--timeout", "3000", "--format", "detailed")
	if code != 14 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	for _, kept := range []string{`"wait_status":"provider-error"`, `"role":"implementer"`, `"kind":"grok"`, `"lane":"build"`, `"model":"grok-4.7-xhigh"`, `"cause"`} {
		if !strings.Contains(detailed, kept) {
			t.Fatalf("detailed provider stop lacks %s: %s", kept, detailed)
		}
	}
}

// TestSoh769FormatConciseRetiredKindRefusal covers the retired-kind refusal
// emitter under --no-wait (the review's mutant M9 site): the concise line is
// {agent, wait_status, report} with the empty report — the cause, the
// retired kind and the remedy text drop — the refusal exits 2 before any
// transport call, and the detailed control keeps the machine-readable cause
// and the kind.
func TestSoh769FormatConciseRetiredKindRefusal(t *testing.T) {
	f := newDispatchKindFixture(t, "gemini", cursorTUIScreen, "0", false)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 2 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "error" {
		t.Fatalf("wait_status=%s, want error (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"error","report":""}`
	soh769RequireLine(t, f.root, out, want, "concise retired-kind refusal")
	for _, dropped := range []string{"retired-kind", "gemini", "raw", "role", "kind", "composed_prompt", "task_report", "report_exists"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise retired-kind refusal JSON carries %s: %s", dropped, out)
		}
	}
	if calls := dispatchCallsLogged(t, filepath.Join(f.bin, "herdr.calls.jsonl")); len(calls) != 0 {
		t.Fatalf("the refusal touched the transport: %#v", calls)
	}

	f2 := newDispatchKindFixture(t, "gemini", cursorTUIScreen, "0", false)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 2 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	for _, kept := range []string{`"wait_status":"error"`, `"cause":"retired-kind"`, `"kind":"gemini"`, `"raw"`} {
		if !strings.Contains(detailed, kept) {
			t.Fatalf("detailed retired-kind refusal lacks %s: %s", kept, detailed)
		}
	}
}

// TestSoh769FormatConcisePartialKeepsEffective covers the F2 finding: a
// report carrying a [partial] item makes the wait's effective verdict fail
// while the header verdict stays pass. The concise line keeps
// verdict_effective and partial right after verdict, so a concise reader
// never sees pass where the detailed line says fail; the detailed control
// carries the same fields plus the severity and role the projection drops.
func TestSoh769FormatConcisePartialKeepsEffective(t *testing.T) {
	run := func(t *testing.T, format string) (string, string) {
		t.Helper()
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		soh769HeldFixture(t, f)
		soh769StubWaitedDone(t, "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n- [partial] external limit: service unavailable; recorded the evidence and stopped.\n")
		code, out, stderr := f.run(t, "worker", f.brief, "--timeout", "15000", "--format", format)
		if code != 0 {
			t.Fatalf("format=%q code=%d out=%s stderr=%s", format, code, out, stderr)
		}
		return f.root, out
	}

	root, out := run(t, "concise")
	want := `{"agent":"worker","wait_status":"done","report":"` + soh769Report + `","verdict":"pass","verdict_effective":"fail","partial":1,"findings":0}`
	soh769RequireLine(t, root, out, want, "concise partial")
	for _, dropped := range []string{"severity", "env", "role", "kind", "composed_prompt", "task_report"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise partial JSON carries %s: %s", dropped, out)
		}
	}

	_, detailed := run(t, "detailed")
	for _, kept := range []string{`"verdict":"pass"`, `"verdict_effective":"fail"`, `"partial":1`, `"severity"`, `"role":"implementer"`} {
		if !strings.Contains(detailed, kept) {
			t.Fatalf("detailed partial line lacks %s: %s", kept, detailed)
		}
	}
}
