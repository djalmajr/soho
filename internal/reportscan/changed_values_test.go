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
	escaped := ChangedValues("## Sweep\n- `docs/a\\u009bb.md:9` describes the old release\n")
	for _, root := range []string{"C:/work/tree", "/work/tree"} {
		if !escaped.Explains(root, `docs/a\u009bb.md`, 9, "v") {
			t.Errorf("root %s: the answer with the escaped path does not hold", root)
		}
	}
}

// Bare spans after removed or renamed are old values only when their list ends
// the bullet or an answer follows it.
func TestChangedValuesBareSpans(t *testing.T) {
	for _, tc := range []struct {
		bullet string
		want   []string
	}{
		{"- removed `oldName`; `newName` replaces it", []string{"oldName"}},
		{"- removed `oldName`, `make all` still passes", []string{"oldName"}},
		{"- removed `oldName`: `newName` replaces it", []string{"oldName"}},
		{"- renamed `oldName` to `newName`", []string{"oldName"}},
		{"- renamed `oldName` → `newName`, `other` stays", []string{"oldName"}},
		{"- renamed `a-id`, `b-id`", []string{"a-id", "b-id"}},
		{"- removed `a-id`, `b-id` and `c-id`.", []string{"a-id", "b-id", "c-id"}},
		{"- removed `a-id` and `b-id`: `docs/x.md:3` is a record", []string{"a-id", "b-id"}},
		{"- removed `a-id`, `b-id`, `docs/x.md:3` keeps them", []string{"a-id", "b-id"}},
		{"- removed `a-id`, `b-id` (docs/x.md:3 is a record)", []string{"a-id", "b-id"}},
		{"- removed `a-id`, removed `b-id` in this change", []string{"a-id", "b-id"}},
		{"- removed `a-id`, `b-id`\n  replaces it", []string{"a-id"}},
		{"- removed `a-id`, `b-id`\n- `1` → `2`", []string{"a-id", "b-id", "1"}},
		{"- `d` → `e`, `f` stays", []string{"d"}},
		{"- `d` → `e`, `f`", []string{"d"}},
	} {
		if got := ChangedValues("## Changed values\n\n" + tc.bullet + "\n").Old; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: Old = %q, want %q", tc.bullet, got, tc.want)
		}
	}
}

// The answer after two bare values holds for both.
func TestChangedValuesAnswerAfterTwoValues(t *testing.T) {
	r := ChangedValues("## Changed values\n\n- removed `a-id`, `b-id`: `docs/a.md:9` is a record\n")
	for value, want := range map[string]bool{"a-id": true, "b-id": true, "c-id": false} {
		if got := r.Explains("/work/tree", "docs/a.md", 9, value); got != want {
			t.Errorf("Explains(%s) = %v, want %v", value, got, want)
		}
	}
}

// The lines that continue a declared bullet answer for its value only, like the
// same words on one line. Another bullet after it is an answer of its own.
func TestChangedValuesContinuedBullet(t *testing.T) {
	const head = "## Changed values\n\n"
	for name, bullet := range map[string]string{
		"one line":     "- removed `old-id`: `docs/a.md` describes the old release\n",
		"two lines":    "- removed `old-id`:\n  `docs/a.md` describes the old release\n",
		"not indented": "- removed `old-id`:\n`docs/a.md` describes the old release\n",
		"three lines":  "- removed `old-id`:\n  `docs/a.md` describes\n  the old release\n",
		"last line":    "- removed `old-id`,\n  which has one more use:\n  `docs/a.md` describes the old release\n",
	} {
		r := ChangedValues(head + bullet)
		if !r.Explains("/work/tree", "docs/a.md", 3, "old-id") {
			t.Errorf("%s: the answer does not hold for the declared value", name)
		}
		if r.Explains("/work/tree", "docs/a.md", 3, "another text") {
			t.Errorf("%s: the answer holds for another value", name)
		}
	}
	for name, next := range map[string]string{
		"bullet": "- `docs/a.md` describes the old release\n", "paragraph": "\n`docs/a.md` describes the old release\n",
		"heading": "### Kept\n`docs/a.md` describes the old release\n",
	} {
		if !ChangedValues(head+"- removed `old-id`\n"+next).Explains("/work/tree", "docs/a.md", 3, "another text") {
			t.Errorf("a %s after the declared bullet is not an answer of its own", name)
		}
	}
}
