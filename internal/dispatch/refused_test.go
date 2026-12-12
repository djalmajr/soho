package dispatch

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/taskreport"
)

func writeRefusedTestPointer(t *testing.T, sd, agent, current string) {
	t.Helper()
	pointer := jsonjs.O("version", 1, "task_report", filepath.Join(sd, "reports", agent+".current.md"), "current", current, "history", []any{})
	if err := taskreport.WriteTaskReportPointer(sd, agent, pointer); err != nil {
		t.Fatal(err)
	}
}

func TestRefusedRecordRoundTripLive(t *testing.T) {
	sd := t.TempDir()
	prior := filepath.Join(sd, "reports", "worker-old.md")
	writeRefusedTestPointer(t, sd, "worker", prior)
	at := time.Date(2026, 12, 11, 22, 30, 0, 0, time.FixedZone("UTC-3", -3*60*60))
	if err := RecordRefusal(sd, "worker", "/tmp/brief.md", "brief /tmp/brief.md: over the slice size limits", prior, at); err != nil {
		t.Fatal(err)
	}
	got := LiveRefusal(sd, "worker")
	if got == nil {
		t.Fatal("LiveRefusal = nil, want the recorded refusal")
	}
	want := Refusal{Version: 1, At: "2026-12-12T01:30:00Z", Brief: "/tmp/brief.md", Message: "brief /tmp/brief.md: over the slice size limits", PriorCurrent: prior}
	if *got != want {
		t.Fatalf("LiveRefusal = %+v, want %+v", *got, want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(sd, "refused", "worker.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("record mode = %o, want 600", info.Mode().Perm())
		}
		dirInfo, err := os.Stat(filepath.Join(sd, "refused"))
		if err != nil {
			t.Fatal(err)
		}
		if dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("refused dir mode = %o, want 700", dirInfo.Mode().Perm())
		}
	}
}

func TestRefusedSupersededByNewerPointer(t *testing.T) {
	sd := t.TempDir()
	writeRefusedTestPointer(t, sd, "worker", "/old/report.md")
	if err := RecordRefusal(sd, "worker", "/tmp/brief.md", "refused", "/old/report.md", time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	if LiveRefusal(sd, "worker") == nil {
		t.Fatal("record must be live while the pointer still names prior_current")
	}
	writeRefusedTestPointer(t, sd, "worker", "/new/report.md")
	if got := LiveRefusal(sd, "worker"); got != nil {
		t.Fatalf("LiveRefusal after the pointer moved = %+v, want nil", got)
	}
}

func TestRefusedMalformedRecordIsAbsent(t *testing.T) {
	sd := t.TempDir()
	writeRefusedTestPointer(t, sd, "worker", "/old/report.md")
	if err := os.MkdirAll(filepath.Join(sd, "refused"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"not json":      "{nope\n",
		"wrong version": `{"version":2,"at":"2026-12-12T01:30:00Z","brief":"/b.md","message":"m","prior_current":"/old/report.md"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(sd, "refused", "worker.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := LiveRefusal(sd, "worker"); got != nil {
				t.Fatalf("LiveRefusal = %+v, want nil for a malformed record", got)
			}
		})
	}
}

func TestRefusedInvalidAgentNameWritesNothing(t *testing.T) {
	sd := t.TempDir()
	for _, agent := range []string{"../x", "..\\x", "a/b", "", "Worker", "-lead"} {
		if err := RecordRefusal(sd, agent, "/tmp/brief.md", "refused", "", time.Unix(1700000000, 0)); err == nil {
			t.Fatalf("RecordRefusal(%q) = nil error, want refusal", agent)
		}
		if got := LiveRefusal(sd, agent); got != nil {
			t.Fatalf("LiveRefusal(%q) = %+v, want nil", agent, got)
		}
		ClearRefusal(sd, agent) // must not panic or write
	}
	entries, err := os.ReadDir(sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() == "refused" {
			files, rerr := os.ReadDir(filepath.Join(sd, "refused"))
			if rerr != nil {
				t.Fatal(rerr)
			}
			if len(files) != 0 {
				t.Fatalf("an invalid agent wrote refused files: %v", files)
			}
		}
		if strings.Contains(entry.Name(), "x") {
			t.Fatalf("path traversal wrote %s inside the state dir", entry.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(sd), "x.json")); !os.IsNotExist(err) {
		t.Fatalf("path traversal escaped the state dir: stat err=%v", err)
	}
}

func TestRefusedClearRemovesOnlyOwnRecord(t *testing.T) {
	sd := t.TempDir()
	writeRefusedTestPointer(t, sd, "worker", "")
	writeRefusedTestPointer(t, sd, "scout", "")
	for _, agent := range []string{"worker", "scout"} {
		if err := RecordRefusal(sd, agent, "/tmp/brief.md", "refused", "", time.Unix(1700000000, 0)); err != nil {
			t.Fatal(err)
		}
	}
	ClearRefusal(sd, "worker")
	if got := LiveRefusal(sd, "worker"); got != nil {
		t.Fatalf("cleared record still live: %+v", got)
	}
	if got := LiveRefusal(sd, "scout"); got == nil {
		t.Fatal("clearing one agent removed another agent's record")
	}
	ClearRefusal(sd, "worker") // idempotent
}
