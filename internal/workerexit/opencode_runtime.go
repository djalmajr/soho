//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed opencode_plugin_server.ts
var opencodeServerPlugin string

//go:embed opencode_plugin_tui.ts
var opencodeTUIPlugin string

const (
	opencodePluginDir    = "opencode-plugin"
	opencodeRequestFile  = "opencode-request"
	opencodeCleanupFile  = "opencode-cleanup"
	opencodeTUIReadyFile = "opencode-tui-ready"

	opencodeStartupLimit = 10 * time.Second
	opencodeCloseLimit   = 10 * time.Second
)

var (
	opencodeListenLine   = regexp.MustCompile(`^server listening on http://127\.0\.0\.1:([1-9][0-9]{0,4})$`)
	opencodePasswordLine = regexp.MustCompile(`^server password ([^[:space:]]+)$`)
)

// OpenCodeLaunch is the private adapter input. Env holds only the launch's
// explicit overrides; the caller's whole environment is inherited by the
// children without being copied into any state file or diagnostic.
type OpenCodeLaunch struct {
	Root     string
	Program  string
	Args     []string // compatible arguments after --server <url> is prepended
	Cwd      string
	Env      map[string]string
	Terminal string
	Nonce    string
	Startup  time.Duration
	Close    time.Duration
}

// OpenCodeRuntime owns exactly one server process and its attached TUI. The
// generated password stays in an unexported field and is never formatted.
type OpenCodeRuntime struct {
	mu                sync.Mutex
	launch            OpenCodeLaunch
	server            *exec.Cmd
	tui               *exec.Cmd
	url               string
	password          string
	requested         bool
	completion        chan struct{}
	completionErr     error
	completionStarted bool
	ready             OpenCodeReady
	assets            []ownedLeaf
	reaped            bool
}

// reserveCompletion is the single ownership transition for a Cmd.Wait. The
// winner either owns the reap goroutine (force=false) or the synchronous
// rollback reap (force=true). Everyone else only kills and waits on the
// completion channel; no child is ever Waited twice.
func (r *OpenCodeRuntime) reserveCompletion(force bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.completion == nil {
		r.completion = make(chan struct{})
	}
	if r.completionStarted {
		return false
	}
	r.completionStarted = true
	if !force {
		go func() {
			r.setCompletion(r.finishOwned())
			close(r.completion)
		}()
	}
	return true
}

// OpenCodeReady is the versioned receipt of the exact attached TUI this
// runtime observed. It carries no configuration, prompt or handshake value.
type OpenCodeReady struct {
	Version  int    `json:"version"`
	Terminal string `json:"terminal"`
	Nonce    string `json:"nonce"`
	PID      int    `json:"pid"`
}

// Ready returns the observed child identity once the private plugin receipt
// has been verified. It never returns the password or config content.
func (r *OpenCodeRuntime) Ready() (OpenCodeReady, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ready.PID <= 0 || !ValidTerminal(r.ready.Terminal) || !ValidNonce(r.ready.Nonce) {
		return OpenCodeReady{}, false
	}
	return r.ready, true
}

// URL returns only the loopback URL the attached TUI uses. It never returns
// the password or any configuration content.
func (r *OpenCodeRuntime) URL() string { return r.url }

// StartOpenCode starts the owned server, consumes its bounded readiness and
// starts exactly one attached TUI. Any failure before both children exist
// reaps only the processes this adapter started.
func StartOpenCode(ctx context.Context, launch OpenCodeLaunch) (*OpenCodeRuntime, error) {
	if !filepath.IsAbs(launch.Program) || !ValidTerminal(launch.Terminal) || !ValidNonce(launch.Nonce) {
		return nil, ErrMalformed
	}
	root, err := checkRoot(launch.Root)
	if err != nil {
		return nil, err
	}
	startup := launch.Startup
	if startup <= 0 {
		startup = opencodeStartupLimit
	}
	closeLimit := launch.Close
	if closeLimit <= 0 {
		closeLimit = opencodeCloseLimit
	}
	launch.Root = root
	launch.Startup, launch.Close = startup, closeLimit

	r := &OpenCodeRuntime{launch: launch, completion: make(chan struct{})}
	prepared, err := r.prepare()
	if err != nil {
		return nil, err
	}
	r.assets = prepared
	defer func() {
		if err != nil {
			r.Rollback()
			for i := len(prepared) - 1; i >= 0; i-- {
				opencodeRemoveOwned(prepared[i].path, prepared[i].info)
			}
		}
	}()

	readyCtx, cancel := context.WithTimeout(ctx, startup)
	defer cancel()
	url, password, err := r.startServer(readyCtx)
	if err != nil {
		return nil, err
	}
	r.url, r.password = url, password
	if startErr := r.startTUI(); startErr != nil {
		err = startErr
		return nil, err
	}
	if readyErr := r.awaitReady(readyCtx); readyErr != nil {
		err = readyErr
		return nil, err
	}
	return r, nil
}

// prepare writes only launch-owned files and returns the exact leaves it
// created, with their inodes, so partial-startup cleanup removes only them.
func (r *OpenCodeRuntime) prepare() ([]ownedLeaf, error) {
	root := r.launch.Root
	for _, leaf := range []string{opencodeRequestFile, opencodeCleanupFile, opencodeTUIReadyFile, opencodePluginDir} {
		if _, err := os.Lstat(filepath.Join(root, leaf)); !errors.Is(err, os.ErrNotExist) {
			return nil, ErrUnavailable
		}
	}
	plugin := filepath.Join(root, opencodePluginDir)
	if err := os.Mkdir(plugin, 0o700); err != nil {
		return nil, ErrUnavailable
	}
	created := []ownedLeaf{}
	rollback := func() {
		for i := len(created) - 1; i >= 0; i-- {
			opencodeRemoveOwned(created[i].path, created[i].info)
		}
	}
	dirInfo, err := os.Lstat(plugin)
	if err != nil || !dirInfo.IsDir() || !owned(dirInfo) {
		rollback()
		return nil, ErrUnavailable
	}
	created = append(created, ownedLeaf{plugin, dirInfo})
	pkg := `{"name":"soho-workerexit-opencode","type":"module","private":true,"exports":{".":"./server.ts","./tui":"./tui.ts"}}`
	for _, item := range []struct{ path, body string }{
		{filepath.Join(plugin, "package.json"), pkg},
		{filepath.Join(plugin, "server.ts"), opencodeServerPlugin},
		{filepath.Join(plugin, "tui.ts"), opencodeTUIPlugin},
	} {
		info, err := opencodeCreatePrivate(item.path, []byte(item.body))
		if err != nil {
			rollback()
			return nil, err
		}
		created = append(created, ownedLeaf{item.path, info})
	}
	// Copy overrides before merging. The caller's map is never mutated and the
	// merged content lives only in child environments, never on disk: it can
	// carry provider credentials.
	overrides := make(map[string]string, len(r.launch.Env)+2)
	for key, value := range r.launch.Env {
		overrides[key] = value
	}
	inline := overrides["OPENCODE_CONFIG_CONTENT"]
	if _, explicit := overrides["OPENCODE_CONFIG_CONTENT"]; !explicit {
		inline = os.Getenv("OPENCODE_CONFIG_CONTENT")
	}
	merged, err := opencodeAdditiveConfig(inline, plugin)
	if err != nil {
		rollback()
		return nil, err
	}
	overrides["OPENCODE_CONFIG_CONTENT"] = merged
	overrides["SOHO_OC_CLEANUP_DONE"] = filepath.Join(root, opencodeCleanupFile)
	r.launch.Env = overrides
	return created, nil
}

// ownedLeaf is a file or directory this launch created, with the exact inode
// captured at creation so cleanup can never remove a same-UID replacement.
type ownedLeaf struct {
	path string
	info os.FileInfo
}

// opencodeCreatePrivate creates a launch-owned leaf without following a
// symlink and without replacing an existing file.
func opencodeCreatePrivate(path string, body []byte) (os.FileInfo, error) {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil, ErrUnavailable
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, ErrUnavailable
	}
	_, writeErr := file.Write(body)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return nil, ErrUnavailable
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || !owned(info) {
		return nil, ErrUnavailable
	}
	return info, nil
}

// opencodeRemoveOwned deletes only the exact inode this launch created and
// still owns. A replacement file, symlink, FIFO or directory is left intact.
func opencodeRemoveOwned(path string, created os.FileInfo) error {
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || current.Mode()&os.ModeSymlink != 0 || !owned(current) ||
		!os.SameFile(created, current) || current.IsDir() != created.IsDir() {
		return ErrUnavailable
	}
	return os.Remove(path)
}

// The index cleanup in session.go is cross-platform, but these owned leaves
// exist only with the unix runtime. Install the detection there and keep the
// no-op default everywhere else.
func init() { checkAdapterLeavesHook = checkAdapterLeaves }

// opencodePluginFiles are the exact files prepare() creates in the owned
// plugin directory. They are listed here as evidence of what a normal exit
// removes through discardAssets, not as candidates for force-path deletion.
var opencodePluginFiles = []string{"package.json", "server.ts", "tui.ts"}

// checkAdapterLeaves reports an OpenCode root that still carries private
// leaves after a force or abnormal departure. A path's current name, type,
// mode and owner are not creation-time identity: a same-user same-shape
// replacement is indistinguishable at this point and must survive. The
// validated normal-exit path keeps using r.assets and opencodeRemoveOwned,
// which compare to the inode captured when each leaf was created.
func checkAdapterLeaves(root string) error {
	for _, name := range []string{opencodePluginDir, opencodeRequestFile, opencodeCleanupFile, opencodeTUIReadyFile, CodexEndpointFile} {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			return &UnprovenAssets{Root: root}
		}
	}
	return nil
}

// discardAssets runs after normal owned departure, before the supervisor
// reports success. Replacement inodes and unexpected entries stay intact.
func (r *OpenCodeRuntime) discardAssets() error {
	r.mu.Lock()
	assets := append([]ownedLeaf(nil), r.assets...)
	r.mu.Unlock()
	for i := len(assets) - 1; i >= 0; i-- {
		if err := opencodeRemoveOwned(assets[i].path, assets[i].info); err != nil {
			return ErrUnavailable
		}
	}
	entries, err := os.ReadDir(r.launch.Root)
	if err != nil {
		return ErrUnavailable
	}
	for _, entry := range entries {
		switch entry.Name() {
		case SocketFile, ReceiptFile, claimName:
		default:
			return ErrUnavailable
		}
	}
	return nil
}

// opencodeAdditiveConfig appends the launch-owned plugin to the inline config's
// plugin list without touching any other field, including existing global or
// inline plugin entries. Numbers are preserved as json.Number literals.
func opencodeAdditiveConfig(inline, plugin string) (string, error) {
	if plugin == "" {
		return "", ErrInvalid
	}
	if strings.TrimSpace(inline) == "" {
		inline = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(inline))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return "", ErrInvalid
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return "", ErrInvalid
	}
	plugins, _ := root["plugins"].([]any)
	found := false
	for _, item := range plugins {
		if text, ok := item.(string); ok && text == plugin {
			found = true
			break
		}
	}
	if !found {
		root["plugins"] = append(plugins, plugin)
	}
	body, err := json.Marshal(root)
	if err != nil {
		return "", ErrInvalid
	}
	return string(body), nil
}

func (r *OpenCodeRuntime) env(extra map[string]string) []string {
	env := append([]string(nil), os.Environ()...)
	for key, value := range r.launch.Env {
		env = append(env, key+"="+value)
	}
	for key, value := range extra {
		env = append(env, key+"="+value)
	}
	return env
}

// startServer binds no port itself: it asks OpenCode for port zero and accepts
// only a loopback URL plus password actually printed by this exact process.
func (r *OpenCodeRuntime) startServer(ctx context.Context) (string, string, error) {
	cmd := exec.Command(r.launch.Program, "serve", "--hostname", "127.0.0.1", "--port", "0")
	cmd.Dir = r.launch.Cwd
	cmd.Env = r.env(nil)
	cmd.Stdin = nil
	pr, pw, err := os.Pipe()
	if err != nil {
		return "", "", ErrUnavailable
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return "", "", ErrUnavailable
	}
	// The child owns the write end. Closing our copy here guarantees EOF on
	// process exit for both the scanner and the discard reader.
	_ = pw.Close()
	r.server = cmd

	type ready struct{ url, password string }
	found := make(chan ready, 1)
	failed := make(chan struct{}, 1)
	go func() {
		// Only readiness parsing is line-bounded. After it succeeds or fails,
		// the pipe is drained as raw bytes with no retention and no echo.
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 4096), 8192)
		url, password := "", ""
		for scanner.Scan() {
			if url == "" {
				if match := opencodeListenLine.FindStringSubmatch(scanner.Text()); match != nil {
					if port, err := strconv.Atoi(match[1]); err == nil && port > 0 && port <= 65535 {
						url = "http://127.0.0.1:" + match[1]
					}
				}
			}
			if password == "" {
				if match := opencodePasswordLine.FindStringSubmatch(scanner.Text()); match != nil {
					password = match[1]
				}
			}
			if url != "" && password != "" {
				conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strings.TrimPrefix(url, "http://127.0.0.1:")), 500*time.Millisecond)
				if err != nil {
					url = ""
					continue
				}
				_ = conn.Close()
				select {
				case found <- ready{url: url, password: password}:
				default:
				}
				break
			}
		}
		if url == "" || password == "" {
			select {
			case failed <- struct{}{}:
			default:
			}
		}
		_, _ = io.Copy(io.Discard, pr)
		_ = pr.Close()
	}()

	select {
	case value := <-found:
		return value.url, value.password, nil
	case <-failed:
		return "", "", ErrUnavailable
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
}

// awaitReady reads the private versioned receipt from the attached TUI and
// requires the exact child PID, terminal and nonce. No config or handshake
// value is copied into an error or a log.
func (r *OpenCodeRuntime) awaitReady(ctx context.Context) error {
	path := filepath.Join(r.launch.Root, opencodeTUIReadyFile)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		info, err := os.Lstat(path)
		if err == nil {
			if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 ||
				info.Mode().Perm() != 0o600 || !owned(info) {
				return ErrInvalid
			}
			body, readErr := os.ReadFile(path)
			if readErr != nil || len(body) == 0 || len(body) > 4096 {
				return ErrInvalid
			}
			var receipt OpenCodeReady
			if decodeExact(body, 4096, &receipt) != nil || receipt.Version != Version ||
				receipt.Terminal != r.launch.Terminal || receipt.Nonce != r.launch.Nonce ||
				receipt.PID <= 0 || (r.tui.Process != nil && receipt.PID != r.tui.Process.Pid) {
				return ErrInvalid
			}
			current, err := os.Lstat(path)
			if err != nil || !os.SameFile(info, current) {
				return ErrInvalid
			}
			r.mu.Lock()
			r.ready = receipt
			r.assets = append(r.assets, ownedLeaf{path, info})
			r.mu.Unlock()
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return ErrUnavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (r *OpenCodeRuntime) startTUI() error {
	args := append([]string{"--server", r.url}, r.launch.Args...)
	cmd := exec.Command(r.launch.Program, args...)
	cmd.Dir = r.launch.Cwd
	cmd.Env = r.env(map[string]string{
		"OPENCODE_PASSWORD": r.password,
		"SOHO_OC_REQUEST":   filepath.Join(r.launch.Root, opencodeRequestFile),
		"SOHO_OC_NONCE":     r.launch.Nonce,
		"SOHO_OC_TERMINAL":  r.launch.Terminal,
		"SOHO_OC_TUI_READY": filepath.Join(r.launch.Root, opencodeTUIReadyFile),
	})
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return ErrUnavailable
	}
	r.tui = cmd
	return nil
}

// RequestExit writes one exact request for the attached TUI. A duplicate, a
// stale path, a symlink, a wrong terminal/nonce or a wrong child PID refuses
// without touching the file. No text is typed, submitted or cleared.
func (r *OpenCodeRuntime) RequestExit(terminal, nonce string, tuiPID int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tui == nil || r.tui.Process == nil || r.requested || r.ready.PID <= 0 ||
		terminal != r.launch.Terminal || nonce != r.launch.Nonce || tuiPID != r.ready.PID {
		return ErrInvalid
	}
	path := filepath.Join(r.launch.Root, opencodeRequestFile)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return ErrInvalid
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrInvalid
	}
	info, statErr := file.Stat()
	_, writeErr := io.WriteString(file, nonce+"\n")
	closeErr := file.Close()
	if statErr != nil || writeErr != nil || closeErr != nil {
		if info != nil {
			_ = opencodeRemoveOwned(path, info)
		}
		return ErrInvalid
	}
	r.assets = append(r.assets, ownedLeaf{path, info})
	r.requested = true
	return nil
}

// Wait observes the attached TUI's normal exit, then signals only the exact
// owned server and requires its typed 143 status and completed cleanup marker.
// A deadline returns a refusal without killing either child: a still-running
// callback must be allowed to finish.
func (r *OpenCodeRuntime) Wait(ctx context.Context) error {
	r.mu.Lock()
	if r.tui == nil || r.server == nil || !r.requested {
		r.mu.Unlock()
		return ErrUnavailable
	}
	r.mu.Unlock()
	r.reserveCompletion(false)
	completion := r.completionChannel()
	waitCtx, cancel := context.WithTimeout(ctx, r.launch.Close)
	defer cancel()
	select {
	case <-completion:
		return r.result()
	case <-waitCtx.Done():
		// The controller's deadline is independent. The owned completion
		// goroutine keeps waiting; no forced termination is issued here.
		return waitCtx.Err()
	}
}

// Await observes the same single owned completion without requiring a
// request or a controller Wait, so an independently closed worker can still
// be reaped and classified by the process owner.
func (r *OpenCodeRuntime) Await() error {
	r.reserveCompletion(false)
	<-r.completionChannel()
	return r.result()
}

func (r *OpenCodeRuntime) completionChannel() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.completion == nil {
		r.completion = make(chan struct{})
	}
	return r.completion
}

func (r *OpenCodeRuntime) result() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.completionErr
}

// finishOwned is the only place that waits on either child. Every terminal
// TUI outcome, including an abnormal or independently observed exit, still
// retires the exact owned server exactly once.
func (r *OpenCodeRuntime) finishOwned() error {
	var tuiErr error
	if r.tui != nil && r.tui.Process != nil {
		tuiErr = r.tui.Wait()
	} else {
		tuiErr = ErrUnavailable
	}
	var serverErr error
	if r.server != nil && r.server.Process != nil {
		signalErr := r.server.Process.Signal(syscall.SIGTERM)
		serverErr = r.server.Wait()
		if signalErr != nil {
			serverErr = ErrUnavailable
		}
	} else {
		serverErr = ErrUnavailable
	}
	var outcomeErr error
	var exited *exec.ExitError
	if !errors.As(serverErr, &exited) || exited.ExitCode() != 143 {
		outcomeErr = fmt.Errorf("opencode: owned server exit was not the typed normal 143 status")
	} else if status, ok := exited.Sys().(syscall.WaitStatus); !ok || status.Signaled() {
		outcomeErr = fmt.Errorf("opencode: owned server exit was a raw signal, not a typed normal status")
	} else {
		cleanupPath := filepath.Join(r.launch.Root, opencodeCleanupFile)
		cleanupInfo := readOpenCodeCleanup(cleanupPath)
		if cleanupInfo == nil {
			outcomeErr = fmt.Errorf("opencode: server cleanup did not complete")
		} else {
			r.mu.Lock()
			r.assets = append(r.assets, ownedLeaf{cleanupPath, cleanupInfo})
			r.reaped = true
			r.mu.Unlock()
		}
	}
	if tuiErr != nil {
		return fmt.Errorf("opencode: attached TUI did not exit normally (%v)", tuiErr)
	}
	return outcomeErr
}

func readOpenCodeCleanup(path string) os.FileInfo {
	const marker = "done\n"
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !owned(info) {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(file, int64(len(marker)+1)))
	if err != nil || string(body) != marker {
		return nil
	}
	return info
}

func (r *OpenCodeRuntime) setCompletion(err error) {
	r.mu.Lock()
	r.completionErr = err
	r.mu.Unlock()
}

// Rollback either owns the synchronous forced reap or, when another owner is
// already waiting, only kills. There is exactly one Cmd.Wait per child and
// the ownership transition is made under a single mutex.
func (r *OpenCodeRuntime) Rollback() {
	owned := r.reserveCompletion(true)
	if !owned {
		if r.tui != nil && r.tui.Process != nil {
			_ = r.tui.Process.Kill()
		}
		if r.server != nil && r.server.Process != nil {
			_ = r.server.Process.Kill()
		}
		return
	}
	completion := r.completionChannel()
	if r.tui != nil && r.tui.Process != nil {
		_ = r.tui.Process.Kill()
		_ = r.tui.Wait()
	}
	if r.server != nil && r.server.Process != nil {
		_ = r.server.Process.Kill()
		_ = r.server.Wait()
	}
	r.setCompletion(ErrUnavailable)
	close(completion)
}
