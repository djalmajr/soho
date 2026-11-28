package workerexit

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// LegacyGeminiLauncherEnv identifies the private launch directory in a newly
// allocated legacy pane. The directory is also the first PATH entry there.
const LegacyGeminiLauncherEnv = "SOHO_LEGACY_GEMINI_LAUNCH"

const (
	legacyGeminiLaunchFile  = "legacy-launch-v1.json"
	LegacyChildIdentityFile = "child-v1.json"
)

type legacyGeminiLaunch struct {
	Version   int    `json:"version"`
	Program   string `json:"program"`
	ProgramID string `json:"program_id,omitempty"`
}

// PrepareLegacyGeminiLauncher binds the native executable and the Soho
// executable in an owned directory, before allocating the pane. Herdr still
// starts its canonical gemini command and supplies its ordinary arguments.
func PrepareLegacyGeminiLauncher(root, executable, program string) error {
	dir, err := checkRoot(root)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(executable) || !filepath.IsAbs(program) {
		return ErrMalformed
	}
	launcherInfo, runErr := os.Stat(executable)
	programInfo, programErr := os.Stat(program)
	if runErr != nil || programErr != nil ||
		!launcherInfo.Mode().IsRegular() || launcherInfo.Mode().Perm()&0o111 == 0 ||
		!programInfo.Mode().IsRegular() || programInfo.Mode().Perm()&0o111 == 0 ||
		os.SameFile(launcherInfo, programInfo) {
		return ErrUnavailable
	}
	body := encode(legacyGeminiLaunch{Version: Version, Program: program, ProgramID: legacyProgramID(programInfo)})
	if len(body) == 0 || len(body) > MaxReceiptBytes {
		return ErrInvalid
	}
	path := filepath.Join(dir, legacyGeminiLaunchFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnavailable
	}
	created, statErr := f.Stat()
	written, writeErr := f.Write(body)
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || written != len(body) || closeErr != nil ||
		os.Symlink(executable, filepath.Join(dir, "gemini")) != nil {
		if current, err := os.Lstat(path); err == nil && created != nil && os.SameFile(created, current) {
			_ = os.Remove(path)
		}
		return ErrUnavailable
	}
	return nil
}

// RunLegacyGeminiLauncher routes only the private gemini alias. It passes
// the canonical argv to the supervisor with the inherited terminal.
func RunLegacyGeminiLauncher(argv []string) (handled bool, code int, err error) {
	root := os.Getenv(LegacyGeminiLauncherEnv)
	if len(argv) == 0 || filepath.Base(argv[0]) != "gemini" || root == "" {
		return false, 0, nil
	}
	const refusal = 125
	dir, err := checkRoot(root)
	if err != nil {
		return true, refusal, err
	}
	running, err := platform.WorkerExecutable()
	if err != nil {
		return true, refusal, ErrUnavailable
	}
	runningInfo, runErr := os.Stat(running)
	aliasInfo, aliasErr := os.Stat(filepath.Join(dir, "gemini"))
	if runErr != nil || aliasErr != nil || !os.SameFile(runningInfo, aliasInfo) {
		return true, refusal, ErrInvalid
	}
	program, _, err := readLegacyGeminiProgram(dir)
	if err != nil {
		return true, refusal, err
	}
	programInfo, err := os.Stat(program)
	if err != nil || !programInfo.Mode().IsRegular() || programInfo.Mode().Perm()&0o111 == 0 ||
		os.SameFile(runningInfo, programInfo) {
		return true, refusal, ErrInvalid
	}
	_ = os.Unsetenv(LegacyGeminiLauncherEnv)
	if path, present := os.LookupEnv("PATH"); present {
		entries := filepath.SplitList(path)
		entries = slices.DeleteFunc(entries, func(entry string) bool { return entry == dir })
		_ = os.Setenv("PATH", strings.Join(entries, string(os.PathListSeparator)))
	}
	if len(argv) == 2 && (argv[1] == "--version" || argv[1] == "--help" || argv[1] == "-h") {
		// Capability probes retain the native output and status without
		// claiming the launch directory or starting a supervisor.
		if err := platform.WorkerEnvExec([]string{"--", program, argv[1]}); err != nil {
			return true, refusal, ErrUnavailable
		}
		return true, 0, nil
	}
	pane := os.Getenv("HERDR_PANE_ID")
	if !ValidLegacyTerminal(pane) {
		return true, refusal, ErrInvalid
	}
	args := append([]string{"--root", dir, "--adapter", LegacyGeminiAdapter, "--", program}, argv[1:]...)
	code, err = Supervise(args)
	return true, code, err
}

func readLegacyGeminiProgram(dir string) (string, string, error) {
	path := filepath.Join(dir, legacyGeminiLaunchFile)
	f, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return "", "", ErrInvalid
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() <= 0 || info.Size() > MaxReceiptBytes {
		return "", "", ErrInvalid
	}
	body, err := io.ReadAll(io.LimitReader(f, MaxReceiptBytes+1))
	if err != nil {
		return "", "", ErrInvalid
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) || current.Size() != int64(len(body)) {
		return "", "", ErrInvalid
	}
	var launch legacyGeminiLaunch
	if decodeExact(body, MaxReceiptBytes, &launch) != nil || launch.Version != Version || !filepath.IsAbs(launch.Program) {
		return "", "", ErrInvalid
	}
	return launch.Program, launch.ProgramID, nil
}

// legacyProgramIDFromPath returns the prepared inode identity for the index.
func legacyProgramIDFromPath(program string) string {
	info, err := os.Stat(program)
	if err != nil {
		return ""
	}
	return legacyProgramID(info)
}

// legacyChildIdentity is the launch-owned proof written by the private
// supervisor before it publishes the receipt. The controller reads it to bind
// the exact direct child, its start identity and the prepared plan.
type legacyChildIdentity struct {
	Version   int    `json:"version"`
	ChildPID  int    `json:"child_pid"`
	Start     string `json:"start"`
	ProgramID string `json:"program_id,omitempty"`
}

// ReadLegacyChildIdentity reads the bounded launch-owned child proof. An
// absent, nonregular, replaced or malformed leaf is unknown, never positive.
func ReadLegacyChildIdentity(root string) (legacyChildIdentity, error) {
	var proof legacyChildIdentity
	dir, err := checkRoot(root)
	if err != nil {
		return proof, err
	}
	path := filepath.Join(dir, LegacyChildIdentityFile)
	info, err := ownedFile(path, 0)
	if err != nil || !info.Mode().IsRegular() {
		return proof, ErrUnavailable
	}
	f, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return proof, ErrUnavailable
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(MaxReceiptBytes+1)))
	if err != nil {
		return proof, ErrUnavailable
	}
	if decodeExact(data, MaxReceiptBytes, &proof) != nil || proof.Version != Version || proof.ChildPID <= 0 || proof.Start == "" {
		return legacyChildIdentity{}, ErrInvalid
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, after) || after.Size() != info.Size() {
		return legacyChildIdentity{}, ErrUnavailable
	}
	return proof, nil
}

// writeLegacyChildIdentity publishes the launch-owned proof once.
func writeLegacyChildIdentity(root string, proof legacyChildIdentity) error {
	dir, err := checkRoot(root)
	if err != nil {
		return err
	}
	body := encode(proof)
	if len(body) == 0 || len(body) > MaxReceiptBytes {
		return ErrInvalid
	}
	path := filepath.Join(dir, LegacyChildIdentityFile)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return ErrUnavailable
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnavailable
	}
	_, writeErr := f.Write(body)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		return ErrUnavailable
	}
	return nil
}

// LegacyProcessInfo is the full typed process-info envelope the controller
// uses. Every field is required; a sparse, malformed or wrong-pane response is
// unknown and can never stand in for a shell-only foreground.
type LegacyProcessInfo struct {
	PaneID                   string
	ShellPID                 int
	ForegroundProcessGroupID int
	ForegroundPIDs           []int
}

// ParseLegacyProcessInfo decodes one pane process-info envelope for the exact
// pane. It is the single decoder shared by the spawn and release controllers.
func ParseLegacyProcessInfo(raw json.RawMessage, pane string) (LegacyProcessInfo, error) {
	var envelope struct {
		Result struct {
			ProcessInfo struct {
				PaneID                   json.RawMessage   `json:"pane_id"`
				ShellPID                 json.RawMessage   `json:"shell_pid"`
				ForegroundProcessGroupID json.RawMessage   `json:"foreground_process_group_id"`
				ForegroundProcesses      []json.RawMessage `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &envelope) != nil {
		return LegacyProcessInfo{}, ErrInvalid
	}
	info := LegacyProcessInfo{}
	if err := json.Unmarshal(envelope.Result.ProcessInfo.PaneID, &info.PaneID); err != nil || info.PaneID != pane {
		return LegacyProcessInfo{}, ErrInvalid
	}
	shell, err := legacyJSONInt(envelope.Result.ProcessInfo.ShellPID)
	if err != nil || shell <= 0 {
		return LegacyProcessInfo{}, ErrInvalid
	}
	info.ShellPID = shell
	group, err := legacyJSONInt(envelope.Result.ProcessInfo.ForegroundProcessGroupID)
	if err != nil || group <= 0 {
		return LegacyProcessInfo{}, ErrInvalid
	}
	info.ForegroundProcessGroupID = group
	if len(envelope.Result.ProcessInfo.ForegroundProcesses) == 0 {
		return LegacyProcessInfo{}, ErrInvalid
	}
	for _, row := range envelope.Result.ProcessInfo.ForegroundProcesses {
		var proc struct {
			PID json.RawMessage `json:"pid"`
		}
		if json.Unmarshal(row, &proc) != nil {
			return LegacyProcessInfo{}, ErrInvalid
		}
		pid, err := legacyJSONInt(proc.PID)
		if err != nil || pid <= 0 {
			return LegacyProcessInfo{}, ErrInvalid
		}
		info.ForegroundPIDs = append(info.ForegroundPIDs, pid)
	}
	return info, nil
}

func legacyJSONInt(raw json.RawMessage) (int, error) {
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, err
	}
	return value, nil
}

// ShellOnly reports a foreground containing only the verified opening shell.
func (i LegacyProcessInfo) ShellOnly() bool {
	if i.ShellPID <= 0 || len(i.ForegroundPIDs) == 0 {
		return false
	}
	for _, pid := range i.ForegroundPIDs {
		if pid != i.ShellPID {
			return false
		}
	}
	return true
}

func (i LegacyProcessInfo) HasPID(pid int) bool {
	for _, value := range i.ForegroundPIDs {
		if value == pid {
			return true
		}
	}
	return false
}
