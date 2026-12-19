package wait

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const PromptMarker = "Read the file "

// PromptHoldMarker is the hold value a not-received marker records where a
// prompt path could otherwise occur when automatic resubmission is held:
// the review worktree guard refused a further submission, so the prompt may
// have arrived but no later wait may press Enter for it. The shared parser
// recognizes the value before the pointer fallback and yields no path, so
// the held record cannot revive a retry through the legacy last-report-*
// fallback while keeping its ordinary marker shape and status visibility.
const PromptHoldMarker = "<review-guard-hold>"

var promptPathMarker = regexp.MustCompile(`^\S+\s+\S+\s+(.+)$`)
var markerPathShape = regexp.MustCompile(`^\s*\S+\s+\S+\s+.+\s*$`)

func LastNonEmptyLines(screen string, n int) []string {
	screen = strings.ReplaceAll(screen, "\r\n", "\n")
	lines := []string{}
	for _, line := range strings.Split(screen, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if n < len(lines) {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func PromptSitsInInput(screen string) bool {
	for _, line := range LastNonEmptyLines(screen, 15) {
		if strings.Contains(line, PromptMarker) {
			return true
		}
	}
	return false
}

// QueuedMarker is wait's reading of a wait/<agent>.queued marker, shared
// with the dispatch queue-pending guard (SOH-847) so no second grammar
// grows beside it: Accepted is false when the marker sits outside wait's
// grammar — not a single line, a non-numeric epoch, or fewer than two
// fields — and its readers must warn and proceed instead of treating the
// record as pending. Seq is wait's staleness seq ("" when absent: a dash
// seq or a lone field), and Path is the pending brief path exactly as wait
// resolves it: the recorded third field byte for byte, or the legacy
// last-report fallback for the two-field marker. A held record or an
// unresolvable fallback yields no path.
type QueuedMarker struct {
	Accepted bool
	Seq      string
	Path     string
}

// ParseQueuedMarker reads a queued marker through wait's own parser — the
// shape test, MarkerSeq and QueuedPromptPath — so every reader decides
// acceptance, staleness and the pending path the way wait does.
func ParseQueuedMarker(marker, sd, agent string) QueuedMarker {
	text := strings.TrimSpace(marker)
	read := QueuedMarker{}
	if text == "" || strings.ContainsAny(text, "\n\r") {
		return read
	}
	fields := strings.Fields(text)
	if len(fields) < 2 || !uintPattern.MatchString(fields[0]) {
		return read
	}
	if _, err := strconv.ParseInt(fields[0], 10, 64); err != nil {
		return read
	}
	read.Accepted = true
	read.Seq = MarkerSeq(marker)
	read.Path = QueuedPromptPath(marker, sd, agent)
	return read
}

func MarkerSeq(marker string) string {
	parts := strings.Fields(strings.TrimSpace(marker))
	if len(parts) < 2 || parts[1] == "-" {
		return ""
	}
	return parts[1]
}

func MarkerSeqChanged(marker string, current any) bool {
	seq := MarkerSeq(marker)
	cur := jsString(current)
	return seq != "" && cur != "" && seq != cur
}

func QueuedPromptPath(marker, sd, agent string) string {
	path, _ := queuedPromptPath(marker, sd, func() (string, error) {
		report, _ := os.ReadFile(filepath.Join(sd, "last-report-"+agent))
		return string(report), nil
	}, func(path string, stateBrief bool) (bool, error) {
		_, err := os.Stat(path)
		return err == nil, nil
	})
	return path
}

// queuedPromptPath shares the embedded-path and legacy candidate grammar.
// The caller selects the pointer reader and metadata observer; stateBrief
// distinguishes the session brief from the derived report-directory brief.
func queuedPromptPath(marker, sd string, pointer func() (string, error), exists func(path string, stateBrief bool) (bool, error)) (string, error) {
	if parts := promptPathMarker.FindStringSubmatch(strings.TrimSpace(marker)); parts != nil {
		if parts[1] == PromptHoldMarker {
			// A held record carries the hold value, not a path, where the path
			// would sit. It resolves to no path here, before the pointer
			// fallback: falling through would rebuild a retry candidate from
			// last-report-* and let a later wait send Enter for a held review.
			return "", nil
		}
		return parts[1], nil
	}
	report, err := pointer()
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(report)
	if name == "" {
		return "", nil
	}
	base := filepath.Base(name)
	statePrompt := filepath.Join(sd, "briefs", base)
	if ok, err := exists(statePrompt, true); err != nil || ok {
		return statePrompt, err
	}
	stem := strings.TrimSuffix(base, ".md")
	tmpPrompt := filepath.Join(filepath.Dir(name), stem+".brief.md")
	if ok, err := exists(tmpPrompt, false); err != nil || ok {
		return tmpPrompt, err
	}
	return statePrompt, nil
}

func MarkerHasPromptPath(marker string) bool { return markerPathShape.MatchString(marker) }

func QueuedPromptSitsInInput(marker, screen, sd, agent string) bool {
	return queuedPromptMatches(QueuedPromptPath(marker, sd, agent), screen)
}

func queuedPromptMatches(promptPath, screen string) bool {
	if promptPath == "" {
		return false
	}
	for _, line := range LastNonEmptyLines(screen, 3) {
		if strings.Contains(line, promptPath) {
			return true
		}
	}
	return false
}

func jsString(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return toString(value)
}

func toString(value any) string {
	switch v := value.(type) {
	case bool:
		if !v {
			return ""
		}
		return "true"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}
