//go:build (darwin && !ios) || (linux && !android)

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// soh578bWriteReceipt writes a receipt with the test's own nonce, where
// the shared fixture's nonce is fixed.
func soh578bWriteReceipt(t *testing.T, root, terminal, nonce string, supervisorPID, childPID int) {
	t.Helper()
	body := fmt.Sprintf(`{"version":1,"terminal":%q,"nonce":%q,"supervisor_pid":%d,"child_pid":%d}`+"\n",
		terminal, nonce, supervisorPID, childPID)
	if err := os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSoh578bSocketRootCollectable covers the socket rule (SOH-578): a
// root with a request.sock leaf collects only when its receipt is
// readable, both PIDs are proved gone and the successful listing lacks
// its terminal. One live PID, a present terminal, a failed or invalid
// listing, a non-hc transport and an unreadable receipt (however old the
// root is) all keep it.
func TestSoh578bSocketRootCollectable(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	gone := map[int]bool{71001: true, 71002: true}
	failed := transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "failed"}}
	cases := []struct {
		name       string
		rep        transport.Reply[[]transport.View]
		legacy     bool
		unreadable bool
		supPID     int
		childPID   int
		want       string
	}{
		{name: "collects when both pids are gone and the listing lacks the terminal", rep: gcWorkerExitValidListing(), supPID: 71001, childPID: 71002, want: gcWorkerExitRuleSocketPidsGone},
		{name: "collects with another pane listed", rep: gcWorkerExitValidListing("other"), supPID: 71001, childPID: 71002, want: gcWorkerExitRuleSocketPidsGone},
		{name: "keeps when the supervisor pid is live", rep: gcWorkerExitValidListing(), supPID: 71901, childPID: 71002},
		{name: "keeps when the child pid is live", rep: gcWorkerExitValidListing(), supPID: 71001, childPID: 71902},
		{name: "keeps when the terminal is present", rep: gcWorkerExitValidListing("t9"), supPID: 71001, childPID: 71002},
		{name: "keeps when the listing failed", rep: failed, supPID: 71001, childPID: 71002},
		{name: "keeps when the listing is not valid", rep: transport.Reply[[]transport.View]{}, supPID: 71001, childPID: 71002},
		{name: "keeps when the transport is not hc", rep: gcWorkerExitValidListing(), legacy: true, supPID: 71001, childPID: 71002},
		{name: "keeps when the receipt is unreadable", rep: gcWorkerExitValidListing(), unreadable: true, supPID: 71001, childPID: 71002},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := gcWorkerExitScanParent(t)
			gcWorkerExitSeams(t, parent, gone)
			root := gcWorkerExitRootFixture(t, parent, "wx-s")
			if tc.unreadable {
				if err := os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), []byte("not json\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				gcWorkerExitReceiptFixture(t, root, "t9", tc.supPID, tc.childPID)
			}
			gcWorkerExitSocketFixture(t, root)
			// Aged last, past the empty rule's 24 h: an unreadable socket
			// root stays kept even at this age.
			gcWorkerExitAgeFixture(t, root, now, 30*time.Hour)
			env := platform.Env{"SOHO_TRANSPORT": "hc"}
			if tc.legacy {
				env = platform.Env{}
			}
			got := gcWorkerExitScan(gcWorkerExitSvc(tc.rep), env, now)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("scan collected %+v; want kept", got)
				}
				return
			}
			if len(got) != 1 || got[0].path != root || got[0].rule != tc.want {
				t.Fatalf("scan = %+v; want one %s root at %s", got, tc.want, root)
			}
			wantReceipt := workerexit.Identity{
				Terminal:      "t9",
				Nonce:         strings.Repeat("ab", 16),
				SupervisorPID: tc.supPID,
				ChildPID:      tc.childPID,
			}
			if got[0].receipt.Identity != wantReceipt {
				t.Fatalf("stored receipt = %+v; want %+v", got[0].receipt.Identity, wantReceipt)
			}
		})
	}
}

// TestSoh578bSocketRootRemovedByGcYes is the end-to-end socket rule: the
// dry run lists the stale-socket root naming the socket rule, and --yes
// removes it and prunes its launch index entry.
func TestSoh578bSocketRootRemovedByGcYes(t *testing.T) {
	f := gcWorkerExitFixture(t)
	sd := f.stateDir(t)
	parent := gcWorkerExitScanParent(t)
	gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})

	root := gcWorkerExitRootFixture(t, parent, "wx-sock")
	receipt := gcWorkerExitReceiptFixture(t, root, "t9", 71001, 71002)
	gcWorkerExitSocketFixture(t, root)
	idx := gcWorkerExitIndexFixture(t, sd, "t9", root)
	size := int64(len(receipt))

	code, out, errOut := f.run(t, f.env, "gc")
	if code != 0 || errOut != "" {
		t.Fatalf("preview code=%d out=%q err=%q", code, out, errOut)
	}
	want := gcPressureNone + "\n" +
		fmt.Sprintf("would remove %s  %s  0m  worker-exit root (%s)\n", root, humanSize(size), gcWorkerExitRuleSocketPidsGone) +
		"total: " + humanSize(size) + "\n" +
		"run 'soho gc --yes' to remove them\n"
	if out != want {
		t.Fatalf("preview stdout=%q; want\n%s", out, want)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("the preview touched the socket root: %v", err)
	}

	code, out, errOut = f.run(t, f.env, "gc", "--yes")
	if code != 0 || errOut != "" {
		t.Fatalf("--yes code=%d out=%q err=%q", code, out, errOut)
	}
	wantYes := gcPressureNone + "\n" +
		fmt.Sprintf("removed %s  %s\n", root, humanSize(size)) +
		"freed: " + humanSize(size) + "\n"
	if out != wantYes {
		t.Fatalf("--yes stdout=%q; want\n%s", out, wantYes)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("--yes did not remove the socket root: %v", err)
	}
	if _, err := os.Lstat(idx); !os.IsNotExist(err) {
		t.Fatalf("the removed root's index entry remains: %v", err)
	}
}

// TestSoh578bReceiptRewriteKeepsRoot covers receipt identity (SOH-578):
// a receipt rewritten between classify and removal to name another
// terminal, nonce or PID keeps the root, even when the new values would
// pass the PID-gone read on their own. The unchanged control removes.
func TestSoh578bReceiptRewriteKeepsRoot(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	env := platform.Env{"SOHO_TRANSPORT": "hc"}
	gone := map[int]bool{71001: true, 71002: true, 71003: true, 71004: true}
	nonce := strings.Repeat("ab", 16)

	scanOne := func(t *testing.T, socket bool) (string, gcWorkerExitRoot) {
		t.Helper()
		parent := gcWorkerExitScanParent(t)
		gcWorkerExitSeams(t, parent, gone)
		root := gcWorkerExitRootFixture(t, parent, "wx-i")
		soh578bWriteReceipt(t, root, "t9", nonce, 71001, 71002)
		if socket {
			gcWorkerExitSocketFixture(t, root)
		}
		got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), env, now)
		if len(got) != 1 || got[0].path != root {
			t.Fatalf("scan = %+v; want one collected root at %s", got, root)
		}
		return root, got[0]
	}
	keeps := func(t *testing.T, root string, classified gcWorkerExitRoot) {
		t.Helper()
		if err := gcWorkerExitRemove(classified, env); !errors.Is(err, errWorkerExitChanged) {
			t.Fatalf("err = %v; want the changed cause", err)
		}
		if _, err := os.Lstat(root); err != nil {
			t.Fatalf("the kept root was removed: %v", err)
		}
	}

	t.Run("keeps when the terminal is rewritten", func(t *testing.T) {
		root, classified := scanOne(t, false)
		if classified.rule != gcWorkerExitRulePidsGone {
			t.Fatalf("rule = %q; want %q", classified.rule, gcWorkerExitRulePidsGone)
		}
		// t10 is absent from the listing too, so only the identity
		// comparison can keep this root.
		soh578bWriteReceipt(t, root, "t10", nonce, 71001, 71002)
		keeps(t, root, classified)
	})

	t.Run("keeps when the nonce is rewritten", func(t *testing.T) {
		root, classified := scanOne(t, false)
		soh578bWriteReceipt(t, root, "t9", strings.Repeat("cd", 16), 71001, 71002)
		keeps(t, root, classified)
	})

	t.Run("keeps when the supervisor pid is rewritten", func(t *testing.T) {
		root, classified := scanOne(t, false)
		// 71003 also reads proved gone, so only the identity compares.
		soh578bWriteReceipt(t, root, "t9", nonce, 71003, 71002)
		keeps(t, root, classified)
	})

	t.Run("keeps when the child pid is rewritten", func(t *testing.T) {
		root, classified := scanOne(t, false)
		soh578bWriteReceipt(t, root, "t9", nonce, 71001, 71004)
		keeps(t, root, classified)
	})

	t.Run("keeps a socket root when the terminal is rewritten", func(t *testing.T) {
		root, classified := scanOne(t, true)
		if classified.rule != gcWorkerExitRuleSocketPidsGone {
			t.Fatalf("rule = %q; want %q", classified.rule, gcWorkerExitRuleSocketPidsGone)
		}
		soh578bWriteReceipt(t, root, "t10", nonce, 71001, 71002)
		keeps(t, root, classified)
	})

	t.Run("removes when the receipt is unchanged", func(t *testing.T) {
		root, classified := scanOne(t, false)
		if err := gcWorkerExitRemove(classified, env); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Fatalf("the root remains: %v", err)
		}
	})
}
