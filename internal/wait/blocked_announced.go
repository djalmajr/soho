package wait

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// autoBlockCountdownPattern matches Claude Code's auto-block countdown in
// one of its last 20 non-empty screen lines: M:SS or MM:SS. A seconds field
// of 60 or more (99:99) is not a countdown.
var autoBlockCountdownPattern = regexp.MustCompile(`will automatically block this request in (\d{1,2}):(\d{2})\b`)

// autoBlockSlackSeconds is how long past the countdown's end a blocked
// claude worker still counts as busy.
const autoBlockSlackSeconds = 15

// autoBlockMaxAheadSeconds bounds a stored auto-block end: one more than an
// hour ahead counts as absent, so a stale or hostile marker cannot hold a
// wait back indefinitely.
const autoBlockMaxAheadSeconds = 3600

// autoBlockCountdownSeconds returns the remaining countdown seconds from
// the last 20 non-empty lines of screen, preferring the lowest such line
// (the most recent dialog), or 0 when no valid countdown is present.
func autoBlockCountdownSeconds(screen string) (int64, bool) {
	lines := LastNonEmptyLines(screen, 20)
	for i := len(lines) - 1; i >= 0; i-- {
		m := autoBlockCountdownPattern.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		minutes, err1 := strconv.ParseInt(m[1], 10, 64)
		seconds, err2 := strconv.ParseInt(m[2], 10, 64)
		if err1 != nil || err2 != nil || seconds >= 60 {
			continue
		}
		return minutes*60 + seconds, true
	}
	return 0, false
}

// autoBlockUntil reads the stored auto-block end (Unix seconds) and reports
// it only when it is a well-formed value not more than an hour ahead.
func autoBlockUntil(sd, agent string, now int64) (int64, bool) {
	raw, ok := readWaitFile(sd, agent, "auto-block-until")
	if !ok {
		return 0, false
	}
	end, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || end <= 0 || end-now > autoBlockMaxAheadSeconds {
		return 0, false
	}
	return end, true
}

// autoBlockUntilActive reports whether a stored auto-block end is still in
// the future (within the one-hour bound).
func autoBlockUntilActive(sd, agent string, now int64) bool {
	end, ok := autoBlockUntil(sd, agent, now)
	return ok && end > now
}

// autoBlockDeferForScreen defers a blocked claude dialog whose screen shows
// an auto-block countdown: it records the end (countdown plus slack) in
// <state>/wait/<agent>.auto-block-until and reports whether the poll should
// answer working. A later reading in one unbroken block can only bring the
// stored end forward, so a frozen screen expires at the first end, and a
// passed end is not revived. A screen without the countdown never defers,
// also with an end still stored: another dialog took its place. The same for
// another kind of worker; a malformed stored end counts as absent.
func autoBlockDeferForScreen(sd, agent, kind, screen string) bool {
	if kind != "claude" {
		return false
	}
	remaining, ok := autoBlockCountdownSeconds(screen)
	if !ok {
		if strings.TrimSpace(screen) != "" {
			// The next countdown is of another request and has its own end.
			removeWaitFile(sd, agent, "auto-block-until")
		}
		return false
	}
	now := platform.Now().Unix()
	end := now + remaining + autoBlockSlackSeconds
	if end-now > autoBlockMaxAheadSeconds {
		// Longer than the bound that the stored end is read with.
		return false
	}
	if stored, ok := autoBlockUntil(sd, agent, now); ok && stored <= end {
		return stored > now
	}
	writeWaitFile(sd, agent, "auto-block-until", strconv.FormatInt(end, 10)+"\n")
	return true
}

// autoBlockDeferReading is autoBlockDeferForScreen for a dialog whose
// visible screen has not been read yet: it reads it first, and a failed
// read defers nothing.
func autoBlockDeferReading(sd, agent, kind string, svc transport.Services) bool {
	if kind != "claude" {
		return false
	}
	screen, ok := readScreen(svc, agent, "visible", nil)
	if !ok {
		return false
	}
	return autoBlockDeferForScreen(sd, agent, kind, screen)
}

// clearBlockedState drops the auto-block end and the announced mark when a
// worker leaves blocked; both belong to one block and one screen.
func clearBlockedState(sd, agent string) {
	removeWaitFile(sd, agent, "auto-block-until")
	removeWaitFile(sd, agent, "blocked-announced")
}

// blockedAnnouncedHash is the identity of one announced screen: the SHA-256
// of NormalizeApproveScreen, which already makes each run of digits equal.
func blockedAnnouncedHash(screen string) string {
	sum := sha256.Sum256([]byte(NormalizeApproveScreen(screen)))
	return hex.EncodeToString(sum[:])
}

// writeBlockedAnnounced records that a wait printed status (blocked or
// question) for the screen it read, so a later wake child can recognise
// the same block without printing it again.
func writeBlockedAnnounced(sd, agent, status, screen string) {
	writeWaitFile(sd, agent, "blocked-announced", status+"\t"+blockedAnnouncedHash(screen)+"\n")
}

// blockedAnnouncedMatch reports whether the stored mark names exactly this
// status and this screen. A missing or malformed mark matches nothing.
func blockedAnnouncedMatch(sd, agent, status, screen string) bool {
	raw, ok := readWaitFile(sd, agent, "blocked-announced")
	if !ok {
		return false
	}
	parts := strings.Split(raw, "\t")
	if len(parts) != 2 {
		return false
	}
	return parts[0] == status && parts[1] == blockedAnnouncedHash(screen)
}

// blockedAnnouncedPresent reports whether any well-formed mark is stored,
// for the arming warning.
func blockedAnnouncedPresent(sd, agent string) bool {
	raw, ok := readWaitFile(sd, agent, "blocked-announced")
	if !ok {
		return false
	}
	parts := strings.Split(raw, "\t")
	return len(parts) == 2 && (parts[0] == "blocked" || parts[0] == "question") && len(parts[1]) == sha256.Size*2
}

// warnBlocked keeps a warning about a blocked worker for the line that
// announces the block (flushBlocked): a wake child that stays with a block that
// was already announced, and a wait inside the countdown, probe the same screen
// many times, and each probe would say it again. Outside the wait loop it goes
// out at once.
func warnBlocked(sample *probeScreen, message string) {
	if sample == nil || !sample.holdBlocked {
		sendWarning(message)
		return
	}
	sample.blockedWarnings = append(sample.blockedWarnings, message)
}

// flushBlocked sends the warnings that this probe kept.
func (s *probeScreen) flushBlocked() {
	for _, message := range s.blockedWarnings {
		sendWarning(message)
	}
	s.blockedWarnings = nil
}
