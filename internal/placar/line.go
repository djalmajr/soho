package placar

import (
	"fmt"
	"strconv"

	"github.com/djalmajr/soho/internal/jsonjs"
)

// placeholder is the mechanical mark of a value with no reliable source:
// the scoreboard never estimates.
const placeholder = "—"

// tableHeader is the placar header, identical to the scoreboard's.
const tableHeader = "| Data | Projeto | Fatia | Tipo | Modelo | Harness | Min | Rodadas | 1ª revisão P0/P1/P2/P3 | Fiel | Nota | Comentário |"

// row is one slice's scoreboard row. The Fiel, Nota and Comentário columns
// are always empty in this fatia, so they are not fields.
type row struct {
	Date    string // AAAA-MM-DD of the slice's first accepted dispatch
	Project string // the project root folder name
	Slice   string // the slice key
	Type    string // the first edit brief's Type: value; "" when unknown
	Model   string // the first edit sidecar's model; "" when unknown
	Harness string // kind ( effort); "" when unknown
	Minutes *int   // integer minutes of the first edit dispatch to the last non-empty edit report; nil when not reliable
	Rounds  int    // accepted edit-role dispatches
	Review  *reviewCounts
}

// reviewCounts are the P0..P3 counters of a review report header.
type reviewCounts struct{ P0, P1, P2, P3 int }

// cell renders one text column: the placeholder when the value is unknown.
func cell(s string) string {
	if s == "" {
		return placeholder
	}
	return s
}

// text is the Markdown table row of the slice.
func (r row) text() string {
	minutes := placeholder
	if r.Minutes != nil {
		minutes = strconv.Itoa(*r.Minutes)
	}
	review := placeholder
	if r.Review != nil {
		review = fmt.Sprintf("P0 %d/P1 %d/P2 %d/P3 %d", r.Review.P0, r.Review.P1, r.Review.P2, r.Review.P3)
	}
	return "| " + r.Date + " | " + r.Project + " | " + r.Slice + " | " +
		cell(r.Type) + " | " + cell(r.Model) + " | " + cell(r.Harness) + " | " +
		minutes + " | " + strconv.Itoa(r.Rounds) + " | " + review + " |  |  |  |"
}

// json is the --json object of the slice. An unreliable text value is null,
// like minutes and first_review; the key order is the decision's.
func (r row) json() *jsonjs.Object {
	var minutes any
	if r.Minutes != nil {
		minutes = *r.Minutes
	}
	var review any
	if r.Review != nil {
		review = jsonjs.O("p0", r.Review.P0, "p1", r.Review.P1, "p2", r.Review.P2, "p3", r.Review.P3)
	}
	return jsonjs.O(
		"date", r.Date,
		"project", r.Project,
		"slice", r.Slice,
		"type", jsonText(r.Type),
		"model", jsonText(r.Model),
		"harness", jsonText(r.Harness),
		"minutes", minutes,
		"rounds", r.Rounds,
		"first_review", review,
	)
}

// jsonText renders one text value: null when unknown.
func jsonText(s string) any {
	if s == "" {
		return nil
	}
	return s
}
