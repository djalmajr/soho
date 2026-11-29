package release

import (
	"strings"
	"testing"
)

func TestVersionFromBranch(t *testing.T) {
	cases := []struct {
		branch string
		want   string
	}{
		{"release/0.4.0", "0.4.0"},
		{"release/1.2.3", "1.2.3"},
		{"release/0.4.0-rc.1", ""},
		{"release/v0.4.0", ""},
		{"release/0.4.0.1", ""},
		{"release/a.b.c", ""},
		{"release/0.4.", ""},
		{"release/", ""},
		{"main", ""},
		{"release", ""},
		{"feat/SOH-524-release-panel", ""},
		{"origin/release/0.4.0", ""},
	}
	for _, tc := range cases {
		if got := VersionFromBranch(tc.branch); got != tc.want {
			t.Errorf("VersionFromBranch(%q) = %q, want %q", tc.branch, got, tc.want)
		}
	}
}

func TestCompareBranchVersions(t *testing.T) {
	if got := CompareBranchVersions("release/0.3.1", "release/0.4.0"); got != -1 {
		t.Errorf("0.3.1 vs 0.4.0 = %d", got)
	}
	if got := CompareBranchVersions("release/0.10.0", "release/0.9.0"); got != 1 {
		t.Errorf("0.10.0 vs 0.9.0 = %d", got)
	}
	if got := CompareBranchVersions("release/0.4.0", "release/0.4.0"); got != 0 {
		t.Errorf("equal = %d", got)
	}
	if got := CompareBranchVersions("main", "release/0.4.0"); got != -1 {
		t.Errorf("main vs 0.4.0 = %d", got)
	}
}

func TestNewestTag(t *testing.T) {
	// The rc tag must not outrank the final release of the same core.
	if got := NewestTag([]string{"v0.3.1-rc.24", "v0.3.1"}); got != "v0.3.1" {
		t.Errorf("newest = %q, want v0.3.1", got)
	}
	if got := NewestTag([]string{"v0.3.1-rc.24", "v0.3.1-rc.30"}); got != "v0.3.1-rc.30" {
		t.Errorf("newest = %q, want v0.3.1-rc.30", got)
	}
	if got := NewestTag([]string{"v0.3.1-rc.24"}); got != "v0.3.1-rc.24" {
		t.Errorf("newest = %q, want v0.3.1-rc.24", got)
	}
	if got := NewestTag([]string{"v0.3.1-rc.24", "not-a-tag", "v0.3.1"}); got != "v0.3.1" {
		t.Errorf("newest with an invalid tag = %q, want v0.3.1", got)
	}
	if got := NewestTag([]string{"not-a-tag"}); got != "" {
		t.Errorf("newest with no valid tag = %q, want empty", got)
	}
	if got := NewestTag(nil); got != "" {
		t.Errorf("newest empty = %q, want empty", got)
	}
	if got := NewestTag([]string{"v0.10.0", "v0.9.0"}); got != "v0.10.0" {
		t.Errorf("newest = %q, want v0.10.0", got)
	}
}

func TestParseScopeBody(t *testing.T) {
	body := "# Release scope\n\n" +
		"- [ ] SOH-524 the release notes\n" +
		"- [x] SOH-525 the widget\n" +
		"  - [X] SOH-526 nested title\n" +
		"- [ ] #123 a bare number title\n" +
		"- [ ] SOH-527 duplicated key\n" +
		"- [ ] SOH-527 duplicated key, again\n" +
		"- [ ] not-a-key line\n" +
		"- [ ] SOH-528\n" +
		"plain text, no checkbox\n" +
		"- [ ] SOH-529 title with a \x1b[31mcontrol sequence\x1b[0m in it\n"
	items := ParseScopeBody(body)
	if len(items) != 8 {
		t.Fatalf("items = %d: %#v", len(items), items)
	}
	want := []struct {
		key, title string
		checked    bool
	}{
		{"SOH-524", "the release notes", false},
		{"SOH-525", "the widget", true},
		{"SOH-526", "nested title", true},
		{"#123", "a bare number title", false},
		{"SOH-527", "duplicated key", false},
		{"SOH-527", "duplicated key, again", false},
		{"SOH-528", "", false},
		{"SOH-529", "title with a control sequence in it", false},
	}
	for i, w := range want {
		item := items[i]
		if item.Key != w.key || item.Title != w.title || item.Checked != w.checked {
			t.Errorf("item %d = %#v, want %#v", i, item, w)
		}
	}
}

func TestParseScopeBodyEmptyAndNoChecklist(t *testing.T) {
	if items := ParseScopeBody(""); len(items) != 0 {
		t.Errorf("empty body = %#v", items)
	}
	if items := ParseScopeBody("just some prose\nwith a line that is not a task\n"); len(items) != 0 {
		t.Errorf("no checklist = %#v", items)
	}
	if items := ParseScopeBody("- [ ]\n- [ ]   \n"); len(items) != 0 {
		t.Errorf("body with empty keys = %#v", items)
	}
}

func TestParseScopeBodyHandlesCRLF(t *testing.T) {
	items := ParseScopeBody("- [ ] SOH-524 one\r\n- [x] SOH-525 two\r\n")
	if len(items) != 2 || items[0].Key != "SOH-524" || items[1].Checked != true {
		t.Errorf("CRLF items = %#v", items)
	}
}

func TestKeyFromBranch(t *testing.T) {
	cases := []struct{ branch, want string }{
		{"feat/SOH-524-release-panel", "SOH-524"},
		{"fix/SOH-123-the-thing", "SOH-123"},
		{"feat/SOH-524", "SOH-524"},
		{"feat/DJA-603-x", "DJA-603"},
		{"release/0.4.0", ""},
		{"main", ""},
		{"feat/something-123-x", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := KeyFromBranch(tc.branch); got != tc.want {
			t.Errorf("KeyFromBranch(%q) = %q, want %q", tc.branch, got, tc.want)
		}
	}
}

func TestKeyFromTitle(t *testing.T) {
	cases := []struct{ title, want string }{
		{"SOH-524: the release notes", "SOH-524"},
		{"#123 the widget", "#123"},
		{"nothing key-like", ""},
		{"SOH-524 and #123", "SOH-524"},
		{"#123 and SOH-524", "#123"},
		{"SOH-524 with the \x1b[31m", "SOH-524"},
	}
	for _, tc := range cases {
		if got := KeyFromTitle(tc.title); got != tc.want {
			t.Errorf("KeyFromTitle(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}
}

func TestSanitizeLine(t *testing.T) {
	if got := SanitizeLine("hello\x1b[31m world\x1b[0m!"); got != "hello world!" {
		t.Errorf("sanitize = %q", got)
	}
	if got := SanitizeLine("a \x1b[2;3H b \x1b]0;title\x07 c"); got != "a b c" {
		t.Errorf("sanitize = %q", got)
	}
	if got := SanitizeLine("line\nbreak\twith tab"); got != "line break with tab" {
		t.Errorf("sanitize = %q", got)
	}
	if strings.ContainsAny(SanitizeLine("\x00\x01\x02raw"), "\x00\x01\x02") {
		t.Error("control bytes survived")
	}
}
