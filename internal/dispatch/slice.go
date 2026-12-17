package dispatch

// SOH-562 (stage a, decision 1): the 'Slice:' declaration line of a brief.
// A brief may declare the slice its correction rounds belong to with one
// 'Slice: <key>' line at column 0 outside fenced code blocks; the key is a
// lowercase letter or digit followed by at most 63 more lowercase letters,
// digits, dots, underscores or hyphens (64 characters in total). Without
// the line the dispatch derives the slice key from the task lineage (the
// original task's report, the same for the original brief and all its
// amendments); a line whose value is not a key is a lint fault, warn and
// strict alike. The round record itself rides the dispatch sidecar
// (internal/cli/dispatch.go); this file only reads the line and faults a
// malformed one.

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/text"
)

// sliceKeyRE is the declared key grammar (decision 1): a lowercase letter or
// digit, then at most 63 more lowercase letters, digits, dots, underscores
// or hyphens. An uppercase letter, a space, an empty value or anything else
// the grammar denies makes the line malformed.
var sliceKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// SliceDeclaration is the parse of a brief's first 'Slice:' line. Key holds
// the declared key only when the line was well formed; Value keeps the
// trimmed value of the line for the fault message; Found reports whether a
// 'Slice:' line stood at column 0 outside fenced code at all — the 'Slice
// size:' exception line never matches the prefix — and WellFormed reports
// Found with a value the key grammar accepts. A repeated or fenced line
// never counts: the first column-0 line outside a fence decides.
type SliceDeclaration struct {
	Key        string
	Value      string
	Found      bool
	WellFormed bool
}

// DeclaredSlice reads the first 'Slice:' line at column 0 outside fenced
// code blocks, read the way declaredReviewValue reads Review:: the line's
// position decides, not its section. The value is everything after the
// colon, trimmed; the first column-0 line outside a fence decides, a
// repeated or fenced line never counts.
func DeclaredSlice(body string) SliceDeclaration {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] || !strings.HasPrefix(line, "Slice:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "Slice:"))
		if !sliceKeyRE.MatchString(value) {
			return SliceDeclaration{Value: value, Found: true}
		}
		return SliceDeclaration{Key: value, Value: value, Found: true, WellFormed: true}
	}
	return SliceDeclaration{}
}

// sliceLineFault is the decision 1 fault: a 'Slice:' line at column 0
// outside fenced code whose value is not a slice key. It joins the fault
// list like the other declaration faults — warn warns, strict refuses — and
// a well-formed or absent line is no fault: the dispatch derives the slice
// key from the task lineage when the brief declares none.
func sliceLineFault(brief, body string) string {
	decl := DeclaredSlice(body)
	if !decl.Found || decl.WellFormed {
		return ""
	}
	return fmt.Sprintf("brief %s has a malformed 'Slice:' line: '%s' is not a slice key (a lowercase letter or digit, then at most 63 more lowercase letters, digits, dots, underscores or hyphens)", brief, text.SanitizeCause(decl.Value))
}
