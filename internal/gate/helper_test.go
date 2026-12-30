package gate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	queuepkg "github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const helperFlag = "--gate-helper="

// TestMain doubles as the program the gate runs: the test binary re-executed
// with --gate-helper=<mode> behaves as one small fixture program.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], helperFlag) {
		os.Exit(helper(strings.TrimPrefix(os.Args[1], helperFlag), os.Args[2:]))
	}
	// Under the race detector a program sleeps for 1 second as it exits, and
	// the bound of a gate here is often 1 second: the helpers do not sleep.
	if err := os.Setenv("GORACE", fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()})); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func helper(mode string, args []string) int {
	switch mode {
	case "echo":
		fmt.Fprint(os.Stdout, "out-line\n")
		fmt.Fprint(os.Stderr, "err-line\n")
		return 0
	case "exit":
		code, _ := strconv.Atoi(args[0])
		return code
	case "sleep":
		// Bounded by itself so a broken test never leaks the process.
		time.Sleep(60 * time.Second)
		return 0
	case "sleep-ms":
		ms, _ := strconv.Atoi(args[0])
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return 0
	case "touch":
		if err := os.WriteFile(args[0], []byte("ran"), 0o600); err != nil {
			return 1
		}
		return 0
	case "big":
		return bigOutput(args)
	case "probe":
		cwd, _ := os.Getwd()
		stdin, _ := io.ReadAll(os.Stdin)
		fmt.Printf("cwd=%s\nprobe=%s\nstdin=%d\n", cwd, os.Getenv("GATE_PROBE"), len(stdin))
		return 0
	case "argv":
		data, _ := json.Marshal(args)
		fmt.Println(string(data))
		return 0
	case "preflight-fail":
		fmt.Fprint(os.Stderr, "missing thing\nsecond line\n")
		return 7
	case "record":
		f, err := os.OpenFile(args[0], os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return 1
		}
		_, _ = fmt.Fprintln(f, args[1])
		_ = f.Close()
		return 0
	case "turn-wait":
		// waitMs runMs: write waiting, sleep, write running, sleep,
		// exit 0. The gate must count only the running sleep.
		path := os.Getenv("SOHO_TURN_FILE")
		if path == "" {
			return 2
		}
		waitMs, _ := strconv.Atoi(args[0])
		runMs, _ := strconv.Atoi(args[1])
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnWaiting, time.Now()); err != nil {
			return 3
		}
		time.Sleep(time.Duration(waitMs) * time.Millisecond)
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnRunning, time.Now()); err != nil {
			return 4
		}
		time.Sleep(time.Duration(runMs) * time.Millisecond)
		return 0
	case "turn-wait-die":
		// write waiting, then exit with args[0] while still waiting.
		path := os.Getenv("SOHO_TURN_FILE")
		if path == "" {
			return 2
		}
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnWaiting, time.Now()); err != nil {
			return 3
		}
		code, _ := strconv.Atoi(args[0])
		return code
	case "turn-other-clock":
		// waiting in 2020, waitMs of real time, running in 2030.
		path := os.Getenv("SOHO_TURN_FILE")
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnWaiting, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			return 3
		}
		waitMs, _ := strconv.Atoi(args[0])
		time.Sleep(time.Duration(waitMs) * time.Millisecond)
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnRunning, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			return 3
		}
		time.Sleep(200 * time.Millisecond)
		return 0
	case "turn-wait-then-exit":
		// write waiting, sleep waitMs, exit with code args[1].
		if err := queuepkg.WriteTurnFile(os.Getenv("SOHO_TURN_FILE"), queuepkg.TurnWaiting, time.Now()); err != nil {
			return 9
		}
		waitMs, _ := strconv.Atoi(args[0])
		time.Sleep(time.Duration(waitMs) * time.Millisecond)
		code, _ := strconv.Atoi(args[1])
		return code
	case "turn-wait-forever":
		// write waiting, then sleep far past every test bound.
		path := os.Getenv("SOHO_TURN_FILE")
		if path == "" {
			return 2
		}
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnWaiting, time.Now()); err != nil {
			return 3
		}
		time.Sleep(60 * time.Second)
		return 0
	case "turn-running-then-wait":
		// write running, sleep runMs, write waiting (must be
		// ignored), sleep, exit 0.
		path := os.Getenv("SOHO_TURN_FILE")
		if path == "" {
			return 2
		}
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnRunning, time.Now()); err != nil {
			return 3
		}
		runMs, _ := strconv.Atoi(args[0])
		time.Sleep(time.Duration(runMs) * time.Millisecond)
		if err := queuepkg.WriteTurnFile(path, queuepkg.TurnWaiting, time.Now()); err != nil {
			return 4
		}
		time.Sleep(time.Duration(runMs) * time.Millisecond)
		return 0
	case "gate":
		return Run(args, os.Stdout, os.Stderr)
	}
	return helperPlatform(mode, args)
}

func bigOutput(args []string) int {
	outBytes, _ := strconv.Atoi(args[0])
	errBytes, _ := strconv.Atoi(args[1])
	write := func(w io.Writer, n int) {
		chunk := make([]byte, 64<<10)
		for written := 0; written < n; {
			size := min(len(chunk), n-written)
			for i := 0; i < size; i++ {
				chunk[i] = patternByte(written + i)
			}
			if _, err := w.Write(chunk[:size]); err != nil {
				os.Exit(3)
			}
			written += size
		}
	}
	write(os.Stdout, outBytes)
	write(os.Stderr, errBytes)
	return 0
}

func patternByte(i int) byte { return byte('a' + i%23) }

func helperArgs(mode string, extra ...string) []string {
	return append([]string{os.Args[0], helperFlag + mode}, extra...)
}

type outcome struct {
	code   int
	out    string
	errOut string
	prefix string
}

func runGate(t *testing.T, prefix, bound string, argv ...string) outcome {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{prefix, bound, "--"}, argv...)
	code := Run(args, &out, &errOut)
	return outcome{code: code, out: out.String(), errOut: errOut.String(), prefix: prefix}
}

func runGateRaw(t *testing.T, args ...string) outcome {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(args, &out, &errOut)
	return outcome{code: code, out: out.String(), errOut: errOut.String()}
}

func readResult(t *testing.T, prefix string) resultRecord {
	t.Helper()
	data, err := os.ReadFile(prefix + ".result.json")
	if err != nil {
		t.Fatalf("result.json: %v", err)
	}
	var res resultRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil {
		t.Fatalf("result.json %q: %v", data, err)
	}
	return res
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (o outcome) summaryLine(res resultRecord) string {
	return fmt.Sprintf("pid=%d native_exit=%d context_expired=%t wait_joined=%t\n", res.PID, res.NativeExit, res.ContextExpired, res.WaitJoined)
}

var _ = exec.Command
