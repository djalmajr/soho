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

// legacyPrepareProofDirHook is a nil-by-default fixture seam called while the
// new proof directory handle is open, before the launcher publishes a leaf.
var legacyPrepareProofDirHook func(*os.Root)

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
	// Every leaf the supervisor publishes must carry a creation-time proof
	// link before the controller can observe its pathname. The prepared
	// plan and the gemini alias are claimed here, before any terminal exists.
	proofDir, err := legacyEnsureProofDir(dir)
	if err != nil {
		return err
	}
	defer proofDir.Close()
	if legacyPrepareProofDirHook != nil {
		legacyPrepareProofDirHook(proofDir)
	}
	path := filepath.Join(dir, legacyGeminiLaunchFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnavailable
	}
	created, statErr := f.Stat()
	written, writeErr := f.Write(body)
	// Hold the descriptor open through verification and the proof link; the
	// proof check pins the exact inode the producer created.
	proofErr := error(nil)
	if statErr == nil && writeErr == nil && written == len(body) {
		proofErr = legacyLinkLeaf(dir, legacyGeminiLaunchFile, created)
	}
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || written != len(body) || proofErr != nil || closeErr != nil {
		// Leave the launcher file, the alias and any partial proof link
		// alone; the caller removes the whole root and never touches a
		// swapped or foreign leaf.
		return ErrUnavailable
	}
	if err := os.Symlink(executable, filepath.Join(dir, "gemini")); err != nil {
		return ErrUnavailable
	}
	aliasInfo, err := os.Lstat(filepath.Join(dir, "gemini"))
	if err != nil || aliasInfo.Mode()&os.ModeSymlink == 0 || !owned(aliasInfo) {
		// The alias is not the one the producer just made; leave it alone.
		return ErrUnavailable
	}
	if err := legacyLinkLeaf(dir, "gemini", aliasInfo); err != nil {
		// Leave the alias untouched on failure; the caller removes the root.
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

// LegacyNodeID returns the immutable dev:inode identity string the launch
// record pins for an owned path, in the exact stored format. Platforms
// without inode identity return "", where no recorded identity can ever be
// a positive match. Exposed so consumers and tests can distinguish a real
// replacement from inode reuse without reimplementing the format.
func LegacyNodeID(path string) string { return legacyNodeID(path) }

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

// writeLegacyChildIdentity publishes the launch-owned proof once. The
// producer's descriptor is held through the verification and the proof link:
// the proof is anchored to the exact inode the producer created.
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
	created, statErr := f.Stat()
	_, writeErr := f.Write(body)
	proofErr := error(nil)
	if statErr == nil && writeErr == nil {
		proofErr = legacyLinkLeaf(dir, LegacyChildIdentityFile, created)
	}
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || closeErr != nil || proofErr != nil {
		// Remove only the leaf the producer created; a swapped or foreign
		// leaf is left untouched. The proof link is never removed.
		if created != nil {
			if after, err := os.Lstat(path); err == nil && os.SameFile(created, after) {
				_ = os.Remove(path)
			}
		}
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
