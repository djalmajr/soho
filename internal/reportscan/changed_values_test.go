package reportscan

import (
	"reflect"
	"testing"
)

func TestChangedValuesDeclarations(t *testing.T) {
	text := "# Report\n\n- `outside` → `x`\n\n## Changed values\n\n" +
		"- `116` → `117`\n* `a -> b` -> `c`\n- removed `old-id`: the flag is gone\n- Removed: `Old-Label`\n" +
		"- `116` → `118`\n- `` a`b `` → `ab`\n- `no arrow`\n- `one side` →\nplain `text` → `x`\n- added `new`\n" +
		"<!-- - `hidden` → `x` -->\n```\n- `fenced` → `x`\n```\n### Detail\n- `sub` → `x`\n\n## Sweep\n\n- `sweep` → `x`\n"
	want := []string{"116", "a -> b", "old-id", "Old-Label", "a`b", "sub"}
	if got := ChangedValues(text).Old; !reflect.DeepEqual(got, want) {
		t.Fatalf("Old = %q, want %q", got, want)
	}
	if got := ChangedValues("# Report\n").Old; len(got) != 0 {
		t.Fatalf("Old = %q for a report without the section", got)
	}
}

func TestChangedValuesExplains(t *testing.T) {
	for _, tc := range []struct {
		name, text, value string
		line              int
		want              bool
	}{
		{"file with a reason", "## Sweep\n- `docs/a.md` keeps the old text\n", "v", 9, true},
		{"plain path", "## Sweep\n- docs/a.md: a historical record\n", "v", 9, true},
		{"its line", "## Sweep\n- `docs/a.md:9`: a historical record\n", "v", 9, true},
		{"another line", "## Sweep\n- `docs/a.md:8`: a historical record\n", "v", 9, false},
		{"a range", "## Sweep\n- `docs/a.md:7-9`: a historical record\n", "v", 9, true},
		{"a list", "## Sweep\n- docs/a.md:2, 9: a historical record\n", "v", 9, true},
		{"end of a sentence", "## Sweep\nThe old text stays in docs/a.md.\n", "v", 9, true},
		{"no reason", "## Sweep\n- [done] `docs/a.md:9`\n", "v", 9, false},
		{"longer path", "## Sweep\n- `x/docs/a.md` keeps the text\n- `docs/a.md.bak` keeps the text\n", "v", 9, false},
		{"other section", "## Notes\n- `docs/a.md` keeps the text\n", "v", 9, false},
		{"its declared value", "## Changed values\n- `v` → `w`: `docs/a.md` is a record\n", "v", 9, true},
		{"another declared value", "## Changed values\n- `z` → `w`: `docs/a.md` is a record\n", "v", 9, false},
		{"a value that holds the declared one", "## Changed values\n- `v` → `w`: `docs/a.md` is a record\n", "x = v;", 9, true},
		{"a longer word", "## Changed values\n- `v` → `w`: `docs/a.md` is a record\n", "vv", 9, false},
		{"the second declared value", "## Changed values\n- `z` → `y` and `v` → `w`: `docs/a.md` is a record\n", "v", 9, true},
		{"and is not a reason", "## Changed values\n- `z` → `y` and `v` → `w`: `docs/a.md`\n", "v", 9, false},
		{"dot path", "## Sweep\n- `./docs/a.md:9`: a record\n", "v", 9, true},
		{"absolute path", "## Sweep\n- `/work/tree/docs/a.md:9`: a record\n", "v", 9, true},
		{"absolute path without a reason", "## Sweep\n- /work/tree/docs/a.md:9\n", "v", 9, false},
		{"another root", "## Sweep\n- `/work/other/docs/a.md:9`: a record\n", "v", 9, false},
		{"removed is not a reason", "## Changed values\n- removed `v` `docs/a.md`\n", "v", 9, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChangedValues(tc.text).Explains("/work/tree", "docs/a.md", tc.line, tc.value); got != tc.want {
				t.Fatalf("Explains = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestChangedValuesManyOnOneLine(t *testing.T) {
	text := "## Changed values\n\n- `1` → `2`, `3` → `4`; `5` -> `6`: text `7` → `8`\n" +
		"- removed `a-id`, `b-id` and `c-id`, `docs/x.md:3` keeps it\n- `d` → `e`, `f` stays\n"
	want := []string{"1", "3", "5", "a-id", "b-id", "c-id", "d"}
	if got := ChangedValues(text).Old; !reflect.DeepEqual(got, want) {
		t.Fatalf("Old = %q, want %q", got, want)
	}
}

func TestChangedValuesExplainsWindowsPath(t *testing.T) {
	answers := ChangedValues("## Sweep\n- `C:\\work\\tree\\docs\\a.md:9`: a record\n")
	for _, root := range []string{"C:/work/tree", `C:\work\tree`} {
		if !answers.Explains(root, "docs/a.md", 9, "v") {
			t.Errorf("root %s: the answer does not hold", root)
		}
	}
	if answers.Explains("C:/work/other", "docs/a.md", 9, "v") {
		t.Error("an answer for another root holds")
	}
}
