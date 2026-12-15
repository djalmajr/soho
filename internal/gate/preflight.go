package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	queuepkg "github.com/djalmajr/soho/internal/queue"
)

// gateRunConfig is what one gate run reads before its main command:
// the gate.preflight value (SOH-604), whether the main command takes
// the host-wide queue slot (SOH-540), and the two seams tests replace
// (the slot acquisition and the PATH lookup the inferences use). A nil
// Acquire selects the real queue slot; a nil LookPath selects
// exec.LookPath over the caller's PATH.
type gateRunConfig struct {
	Preflight string
	QueueOn   bool
	Acquire   func() (func(), error)
	LookPath  func(string) (string, error)
}

// resolveGateConfig reads the gate keys for a run in dir (the gate's
// working directory; empty selects the process working directory)
// from the user, project and session layers, without the defaults
// layer: LoadMetadataConfigFor never materializes the bundled skill,
// and the readers take only the project layer's values.
func resolveGateConfig(dir string) gateRunConfig {
	env := platform.EnvFromOS()
	cwd := dir
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return gateRunConfig{}
		}
	}
	ctx := core.LoadMetadataConfigFor(env, cwd, core.UserSelection{})
	return gateRunConfig{
		Preflight: core.GatePreflight(&ctx),
		QueueOn:   core.GateQueueOn(&ctx),
	}
}

// runPreflight runs the preflight for one gate run in workdir (empty
// selects the process working directory) and reports whether the main
// command may start. An explicit gate.preflight runs each command
// directly, argv only and never through a shell, in order; the first
// failure stops the gate with exit 125 in the caller, naming the
// command, its exit code and its first stderr line. Without the key,
// only the two inferences apply; with neither, nothing changes.
func runPreflight(cfg gateRunConfig, workdir string, stderr io.Writer) bool {
	if strings.TrimSpace(cfg.Preflight) != "" {
		commands, ok := core.ParseGatePreflight(cfg.Preflight)
		if !ok {
			_, _ = fmt.Fprintf(stderr, "soho: gate: preflight: invalid gate.preflight %q\n", cfg.Preflight)
			return false
		}
		for _, argv := range commands {
			if message := runPreflightCommand(argv, workdir); message != "" {
				_, _ = fmt.Fprintf(stderr, "%s\n", message)
				return false
			}
		}
		return true
	}
	if message := inferredPreflightFailure(workdir, cfg.lookPath()); message != "" {
		_, _ = fmt.Fprintf(stderr, "soho: gate: preflight failed: %s\n", message)
		return false
	}
	return true
}

func (c gateRunConfig) lookPath() func(string) (string, error) {
	if c.LookPath != nil {
		return c.LookPath
	}
	return exec.LookPath
}

const preflightCaptureLimit = 1 << 20

// runPreflightCommand runs one preflight argv directly (no shell) and
// returns "" on success or the failure line naming the command.
func runPreflightCommand(argv []string, workdir string) string {
	cmd := exec.Command(argv[0], argv[1:]...)
	if workdir != "" {
		cmd.Dir = workdir
	}
	cmd.Stdin = nil
	var stdout, stderrLimited bytes.Buffer
	cmd.Stdout = &limitedBuffer{buf: &stdout, limit: preflightCaptureLimit}
	cmd.Stderr = &limitedBuffer{buf: &stderrLimited, limit: preflightCaptureLimit}
	err := cmd.Run()
	if err == nil {
		return ""
	}
	name := strings.Join(argv, " ")
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		message := fmt.Sprintf("soho: gate: preflight failed: %s exited %d", name, exitErr.ExitCode())
		if line := firstLine(stderrLimited.String()); line != "" {
			message += ": " + line
		}
		return message
	}
	return fmt.Sprintf("soho: gate: preflight failed: %s could not start: %v", name, err)
}

type limitedBuffer struct {
	buf   *bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		b.buf.Write(p)
	}
	return n, nil
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return strings.TrimSpace(strings.TrimSuffix(line, "\r"))
}

// inferredPreflightFailure is the no-key inference (SOH-604): a
// package.json with a lint script and no node_modules directory next
// to it, or a go.mod with no go on PATH, in workdir itself. It returns
// "" when neither applies.
func inferredPreflightFailure(workdir string, lookPath func(string) (string, error)) string {
	dir := workdir
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return ""
		}
		dir = wd
	}
	if data, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(data, &pkg) == nil {
			if _, ok := pkg.Scripts["lint"]; ok {
				nodeModules := filepath.Join(dir, "node_modules")
				if info, err := os.Stat(nodeModules); err != nil || !info.IsDir() {
					return fmt.Sprintf("package.json declares a lint script but %s is missing (inferred); install dependencies before the gate", nodeModules)
				}
			}
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
		if _, err := lookPath("go"); err != nil {
			return "go.mod is present but go is not on PATH (inferred); install Go before the gate"
		}
	}
	return ""
}

// acquireQueueSlot takes the host-wide heavy slot the gate's main
// command runs under when gate.queue=on (SOH-540): the same slot
// `soho queue run` takes, resolved from the user configuration file's
// four queue machine keys like buildQueueRunConfig in the CLI. The
// returned release frees it; the caller defers it, so success,
// failure and a signal that ends the supervised run all release.
func acquireQueueSlot(workdir string) (func(), error) {
	env := platform.EnvFromOS()
	opts, err := gateQueueOptions(env)
	if err != nil {
		return nil, err
	}
	project := workdir
	if project == "" {
		project, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	ticket, err := queuepkg.Enqueue(opts, queuepkg.PriorityNormal, "gate", project)
	if err != nil {
		return nil, err
	}
	hold, err := queuepkg.Acquire(context.Background(), opts, ticket, 2*time.Second, nil)
	if err != nil {
		return nil, err
	}
	return func() { _ = hold.Release() }, nil
}

// gateQueueOptions resolves queue.Options from the user configuration
// file alone, with the queue machine defaults (queue_dir empty,
// queue_slots 1, queue_aging_minutes 60, queue_max_hold_minutes 60)
// and the same validation and ~ expansion `soho queue run` applies.
func gateQueueOptions(env platform.Env) (queuepkg.Options, error) {
	file := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{})
	pairs, err := core.ReadConfigFilePairs(file)
	if err != nil && !os.IsNotExist(err) {
		return queuepkg.Options{}, fmt.Errorf("queue: cannot read user configuration: %v", err)
	}
	values := map[string]string{
		"queue_dir":              "",
		"queue_slots":            "1",
		"queue_aging_minutes":    "60",
		"queue_max_hold_minutes": "60",
	}
	seen := map[string]bool{}
	for _, pair := range pairs {
		if _, known := values[pair.Key]; known {
			values[pair.Key] = pair.Value
			seen[pair.Key] = true
		}
	}
	for key := range values {
		if seen[key] && !core.ConfigValueOk(key, values[key], nil, "") {
			return queuepkg.Options{}, fmt.Errorf("queue: invalid %s %q", key, values[key])
		}
	}
	dir := values["queue_dir"]
	if dir == "~" {
		dir = core.SelectedHomeDir(platform.Current(), env, core.UserSelection{})
	} else if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(core.SelectedHomeDir(platform.Current(), env, core.UserSelection{}), filepath.FromSlash(rest))
	} else if rest, ok := strings.CutPrefix(dir, `~\`); ok {
		dir = filepath.Join(core.SelectedHomeDir(platform.Current(), env, core.UserSelection{}), filepath.FromSlash(strings.ReplaceAll(rest, `\`, "/")))
	}
	slots, _ := strconv.Atoi(values["queue_slots"])
	agingMin, _ := strconv.Atoi(values["queue_aging_minutes"])
	maxHoldMin, _ := strconv.Atoi(values["queue_max_hold_minutes"])
	return queuepkg.Options{
		Dir:     dir,
		Slots:   slots,
		Aging:   time.Duration(agingMin) * time.Minute,
		MaxHold: time.Duration(maxHoldMin) * time.Minute,
		Env:     env,
	}, nil
}
