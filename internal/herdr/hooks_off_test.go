package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-749 (amended): the legacy transport cannot apply worker.hooks_off —
// `herdr agent start` always runs the kind's canonical executable with
// everything after "--" as its arguments — so both legacy arms keep the
// exact release argv/frame and warn once when the key is set to a valid
// value. The wrap lives only in the native Core backend.

const legacyHooksOffWarning = "spawn: worker.hooks_off="

func captureLegacyStderr(t *testing.T) *bytes.Buffer {
	t.Helper()
	var stderr bytes.Buffer
	previous := platform.Stderr
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Stderr = previous })
	return &stderr
}

func legacyPlainStart(t *testing.T, hooksOff string) (*bytes.Buffer, []fakecli.Call) {
	t.Helper()
	root := t.TempDir()
	want := []string{"agent", "start", "worker", "--kind", "pi", "--pane", "p2", "--timeout", "120", "--", "-m", "fast"}
	if _, err := fakecli.Install(t, root, "herdr", []fakecli.Rule{
		{Argv: want, Stdout: `{"result":{"started":true}}`},
	}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	for _, entry := range fakecli.Env([]string{"HOME=" + root, "USERPROFILE=" + root, "XDG_CONFIG_HOME=" + root, "TMPDIR=" + root}, root) {
		k, v, _ := strings.Cut(entry, "=")
		env[k] = v
	}
	stderr := captureLegacyStderr(t)
	got := New(env).Terminal.Start(context.Background(), transport.Start{
		Name: "worker", Kind: "pi", PaneID: "p2", Timeout: "120",
		Args: []string{"-m", "fast"}, HooksOff: hooksOff,
	}, transport.Call{})
	if !got.Valid || got.Err != nil {
		t.Fatalf("plain start=%+v, want the release argv accepted (stderr=%q)", got, stderr.String())
	}
	calls, err := fakecli.ReadCalls(filepath.Join(root, "herdr.calls.jsonl"))
	if err != nil || len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, want) {
		t.Fatalf("calls=%+v err=%v, want one call %q", calls, err, want)
	}
	return stderr, calls
}

func TestSoh749LegacyKeepsArgvAndWarns(t *testing.T) {
	plainWarning := "soho: warning: spawn: worker.hooks_off=feedback is not applied on the legacy transport; SOHO_HOOKS_OFF is not set for 'worker'\n"
	for _, tc := range []struct {
		name     string
		hooksOff string
		want     string // exact stderr of the plain arm ("" = silent)
	}{
		{name: "plain set warns once", hooksOff: "feedback", want: plainWarning},
		{name: "plain unset silent", hooksOff: ""},
		{name: "plain invalid silent", hooksOff: "bogus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stderr, _ := legacyPlainStart(t, tc.hooksOff)
			if stderr.String() != tc.want {
				t.Fatalf("stderr=%q, want %q", stderr.String(), tc.want)
			}
			if n := strings.Count(stderr.String(), legacyHooksOffWarning); n > 1 {
				t.Fatalf("warning printed %d times, want at most once: %q", n, stderr.String())
			}
		})
	}

	t.Run("configured set warns once and keeps the frame", func(t *testing.T) {
		root := t.TempDir()
		s := configuredRequest(t)
		originalArgs := append([]string(nil), s.Args...)
		s.Timeout = "60000"
		s.HooksOff = "checklist"
		argv := []string{"agent", "start-configured", "worker", "--kind", "opencode", "--pane", "p1", "--timeout", "60000"}
		if _, err := fakecli.InstallWithOptions(t, root, "herdr", []fakecli.Rule{
			{Argv: []string{"status", "server", "--json"}, Stdout: configuredCapability},
			{Argv: argv, Stdout: configuredReady},
		}, fakecli.InstallOptions{CaptureStdin: true}); err != nil {
			t.Fatal(err)
		}
		env := platform.Env{}
		for _, entry := range fakecli.Env([]string{"HOME=" + root, "USERPROFILE=" + root, "XDG_CONFIG_HOME=" + root, "TMPDIR=" + root}, root) {
			k, v, _ := strings.Cut(entry, "=")
			env[k] = v
		}
		stderr := captureLegacyStderr(t)
		got := New(env).Terminal.Start(context.Background(), s, transport.Call{Timeout: 10 * time.Second})
		if !got.Valid || got.Err != nil {
			t.Fatalf("configured start=%+v (stderr=%q)", got, stderr.String())
		}
		wantWarning := "soho: warning: spawn: worker.hooks_off=checklist is not applied on the legacy transport; SOHO_HOOKS_OFF is not set for 'worker'\n"
		if stderr.String() != wantWarning {
			t.Fatalf("stderr=%q, want %q", stderr.String(), wantWarning)
		}
		calls, err := fakecli.ReadCalls(filepath.Join(root, "herdr.calls.jsonl"))
		if err != nil || len(calls) != 2 {
			t.Fatalf("calls=%d err=%v", len(calls), err)
		}
		input := calls[1].Stdin
		const prefix = "HERDR_CONFIGURED_START_V1\n"
		body := strings.TrimSuffix(strings.TrimPrefix(input, prefix), "\n")
		var frame struct {
			Params struct {
				Args []string `json:"args"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(body), &frame); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(frame.Params.Args, originalArgs) {
			t.Fatalf("frame args = %q, want the release args %q", frame.Params.Args, originalArgs)
		}
		if !reflect.DeepEqual(s.Args, originalArgs) {
			t.Fatalf("caller args mutated: %q, want %q", s.Args, originalArgs)
		}
	})
}

func TestSoh749LegacyHooksOffWarningOncePerNameValuePerInstance(t *testing.T) {
	// F3 (legacy arm): two Start calls on the same backend instance with the
	// same (name, value) warn once; a different value warns again.
	root := t.TempDir()
	want := []string{"agent", "start", "worker", "--kind", "pi", "--pane", "p2", "--timeout", "120", "--", "-m", "fast"}
	if _, err := fakecli.Install(t, root, "herdr", []fakecli.Rule{
		{Argv: want, Stdout: `{"result":{"started":true}}`},
	}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	for _, entry := range fakecli.Env([]string{"HOME=" + root, "USERPROFILE=" + root, "XDG_CONFIG_HOME=" + root, "TMPDIR=" + root}, root) {
		k, v, _ := strings.Cut(entry, "=")
		env[k] = v
	}
	stderr := captureLegacyStderr(t)
	svc := New(env)
	start := transport.Start{Name: "worker", Kind: "pi", PaneID: "p2", Timeout: "120", Args: []string{"-m", "fast"}, HooksOff: "feedback"}
	for i := 0; i < 2; i++ {
		if got := svc.Terminal.Start(context.Background(), start, transport.Call{}); !got.Valid || got.Err != nil {
			t.Fatalf("start %d = %+v, want ready (stderr=%q)", i, got, stderr.String())
		}
	}
	if n := strings.Count(stderr.String(), legacyHooksOffWarning); n != 1 {
		t.Fatalf("warning lines for same (name,value) = %d, want 1: %q", n, stderr.String())
	}
	start.HooksOff = "checklist"
	if got := svc.Terminal.Start(context.Background(), start, transport.Call{}); !got.Valid || got.Err != nil {
		t.Fatalf("start different value = %+v, want ready", got)
	}
	if n := strings.Count(stderr.String(), legacyHooksOffWarning); n != 2 {
		t.Fatalf("warning lines after different value = %d, want 2: %q", n, stderr.String())
	}
}
