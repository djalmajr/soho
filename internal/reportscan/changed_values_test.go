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
		{"removed is not a reason", "## Changed values\n- removed `v` `docs/a.md`\n", "v", 9, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChangedValues(tc.text).Explains("docs/a.md", tc.line, tc.value); got != tc.want {
				t.Fatalf("Explains = %v, want %v", got, tc.want)
			}
		})
	}
}
