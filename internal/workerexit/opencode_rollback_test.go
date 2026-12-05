//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// These tests capture descriptors through nil-by-default seams before the
// adapter owns them. A captured descriptor is never closed by the test before
// its postcondition is asserted; cleanup runs after the assertion.

func rbCapturedLeaves(leaves []ownedLeaf) []ownedLeaf {
	out := make([]ownedLeaf, len(leaves))
	copy(out, leaves)
	return out
}

func rbLeafFiles(t *testing.T, leaves []ownedLeaf) []*os.File {
	t.Helper()
	files := make([]*os.File, 0, len(leaves))
	for _, leaf := range leaves {
		if leaf.desc == nil {
			t.Fatalf("owned leaf %s had no descriptor", leaf.path)
		}
		files = append(files, leaf.desc)
	}
	return files
}

func rbTrackFiles(t *testing.T, files ...*os.File) {
	t.Helper()
	for _, file := range files {
		if file == nil {
			continue
		}
		kept := file
		t.Cleanup(func() { _ = kept.Close() })
	}
}

func rbAssertClosed(t *testing.T, files []*os.File) {
	t.Helper()
	for i, file := range files {
		if file == nil {
			t.Errorf("descriptor %d was not captured", i)
			continue
		}
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("descriptor %d still open: %v", i, err)
		}
	}
}

func rbAssertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("path %s survived rollback: %v", path, err)
	}
}

func rbAssertInode(t *testing.T, path string, before os.FileInfo) {
	t.Helper()
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("inode at %s changed: before=%v after=%v err=%v", path, before, after, err)
	}
}

func TestOpenCodeStartFailureReleasesPreparedDescriptors(t *testing.T) {
	cases := []struct {
		name    string
		tuiMode string
		startup time.Duration
		stage   string
		fault   func(*testing.T, *exec.Cmd)
	}{
		{
			name:    "tui-start-refused",
			tuiMode: "tui-ok",
			stage:   "tui-start",
			fault: func(t *testing.T, cmd *exec.Cmd) {
				cmd.Path = filepath.Join(t.TempDir(), "missing-program")
			},
		},
		{
			name:    "readiness-refused",
			tuiMode: "tui-no-ready",
			startup: 300 * time.Millisecond,
			stage:   "readiness",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := ocTestRoot(t)
			launch := ocLaunch(t, root, tc.tuiMode)
			if tc.startup > 0 {
				launch.Startup = tc.startup
			}
			var prepared []ownedLeaf
			var tuiStartAttempted, readinessWaitEntered bool
			opencodePreparedHook = func(leaves []ownedLeaf) { prepared = rbCapturedLeaves(leaves) }
			opencodeTUIStartHook = func(cmd *exec.Cmd) {
				tuiStartAttempted = true
				if tc.fault != nil {
					tc.fault(t, cmd)
				}
			}
			opencodeReadyWaitHook = func() { readinessWaitEntered = true }
			defer func() {
				opencodePreparedHook = nil
				opencodeTUIStartHook = nil
				opencodeReadyWaitHook = nil
			}()

			if _, err := StartOpenCode(context.Background(), launch); err == nil {
				t.Fatal("a failed startup was reported as success")
			}
			switch tc.stage {
			case "tui-start":
				if !tuiStartAttempted {
					t.Fatal("TUI start was not attempted: the failure happened before the intended stage")
				}
			case "readiness":
				if !readinessWaitEntered {
					t.Fatal("readiness wait was not entered: the failure happened before the intended stage")
				}
			}
			if len(prepared) != 4 {
				t.Fatalf("captured %d prepared leaves, want 4", len(prepared))
			}
			files := rbLeafFiles(t, prepared)
			rbTrackFiles(t, files...)
			rbAssertClosed(t, files)
			for _, leaf := range prepared {
				rbAssertAbsent(t, leaf.path)
			}
			if tc.name == "tui-start-refused" {
				rbAssertAbsent(t, filepath.Join(root, opencodeTUIReadyFile))
			}
		})
	}
}

func TestOpenCodeConfigFailureRollsBackOwnedLeaves(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"plugins":`)
	var captured []ownedLeaf
	opencodePrepareRollbackHook = func(created []ownedLeaf) { captured = rbCapturedLeaves(created) }
	defer func() { opencodePrepareRollbackHook = nil }()

	r := &OpenCodeRuntime{launch: launch}
	if _, err := r.prepare(); err != ErrInvalid {
		t.Fatalf("invalid inline config err=%v, want ErrInvalid", err)
	}
	if len(captured) != 4 {
		t.Fatalf("rollback captured %d leaves, want 4", len(captured))
	}
	files := rbLeafFiles(t, captured)
	rbTrackFiles(t, files...)
	rbAssertClosed(t, files)
	rbAssertAbsent(t, filepath.Join(root, opencodePluginDir))
	for _, name := range opencodePluginFiles {
		rbAssertAbsent(t, filepath.Join(root, opencodePluginDir, name))
	}
}

type rbPrepareState struct {
	dirFile     *os.File
	leaves      []ownedLeaf
	writer      *os.File
	replacement os.FileInfo
	err         error
}

func TestOpenCodePartialPrepareFaults(t *testing.T) {
	cases := []struct {
		name    string
		onStage func(*testing.T, string, string, string, *rbPrepareState)
		install func(*testing.T, string, *rbPrepareState)
		verify  func(*testing.T, string, string, *rbPrepareState)
	}{
		{
			name: "plugin-directory-open-refused",
			onStage: func(t *testing.T, root, plugin, stage string, st *rbPrepareState) {
				if stage != "before-open" {
					return
				}
				original := plugin + "-original"
				if err := os.Rename(plugin, original); err != nil {
					st.err = err
					return
				}
				if err := os.Symlink(original, plugin); err != nil {
					st.err = err
					return
				}
				st.replacement, st.err = os.Lstat(plugin)
			},
			verify: func(t *testing.T, root, plugin string, st *rbPrepareState) {
				if st.err != nil {
					t.Fatalf("symlink fault: %v", st.err)
				}
				rbAssertInode(t, plugin, st.replacement)
				info, err := os.Lstat(plugin)
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("plugin path is not the preserved symlink: %v err=%v", info, err)
				}
				if _, err := os.Lstat(plugin + "-original"); err != nil {
					t.Fatalf("original plugin directory was removed: %v", err)
				}
			},
		},
		{
			name: "plugin-directory-stat-failure",
			install: func(t *testing.T, _ string, st *rbPrepareState) {
				opencodeDirStatHook = func(*os.File) error { return ErrUnavailable }
			},
			verify: func(t *testing.T, root, plugin string, st *rbPrepareState) {
				if st.dirFile == nil {
					t.Fatal("no directory descriptor was captured")
				}
				rbAssertClosed(t, []*os.File{st.dirFile})
				if _, err := os.Lstat(plugin); err != nil {
					t.Fatalf("directory was removed before it was owned: %v", err)
				}
			},
		},
		{
			name: "plugin-directory-rebind",
			onStage: func(t *testing.T, root, plugin, stage string, st *rbPrepareState) {
				if stage != "rebind" {
					return
				}
				if err := os.Rename(plugin, plugin+"-original"); err != nil {
					st.err = err
					return
				}
				if err := os.Mkdir(plugin, 0o700); err != nil {
					st.err = err
					return
				}
				st.replacement, st.err = os.Lstat(plugin)
			},
			verify: func(t *testing.T, root, plugin string, st *rbPrepareState) {
				if st.err != nil {
					t.Fatalf("rebind fault: %v", st.err)
				}
				rbAssertInode(t, plugin, st.replacement)
				if st.dirFile == nil {
					t.Fatal("no directory descriptor was captured")
				}
				rbAssertClosed(t, []*os.File{st.dirFile})
				if _, err := os.Lstat(plugin + "-original"); err != nil {
					t.Fatalf("original plugin directory was removed: %v", err)
				}
			},
		},
		{
			name: "plugin-file-collision",
			onStage: func(t *testing.T, root, plugin, stage string, st *rbPrepareState) {
				if stage != "files" {
					return
				}
				path := filepath.Join(plugin, "package.json")
				st.err = os.WriteFile(path, []byte("contender"), 0o600)
				if st.err == nil {
					st.replacement, st.err = os.Lstat(path)
				}
			},
			verify: func(t *testing.T, root, plugin string, st *rbPrepareState) {
				if st.err != nil {
					t.Fatalf("collision fault: %v", st.err)
				}
				rbAssertInode(t, filepath.Join(plugin, "package.json"), st.replacement)
				for _, name := range []string{"server.ts", "tui.ts"} {
					rbAssertAbsent(t, filepath.Join(plugin, name))
				}
			},
		},
		{
			name: "writer-stat-failure",
			install: func(t *testing.T, plugin string, st *rbPrepareState) {
				opencodePrivateStatHook = func(file *os.File) error {
					st.writer = file
					path := filepath.Join(plugin, "package.json")
					if err := os.Rename(path, plugin+"-writer-original"); err != nil {
						st.err = err
					}
					return ErrUnavailable
				}
			},
			verify: func(t *testing.T, root, plugin string, st *rbPrepareState) {
				if st.err != nil {
					t.Fatalf("writer fault: %v", st.err)
				}
				if st.writer == nil {
					t.Fatal("no writer descriptor was captured")
				}
				rbAssertClosed(t, []*os.File{st.writer})
				rbAssertAbsent(t, plugin)
				if _, err := os.Lstat(plugin + "-writer-original"); err != nil {
					t.Fatalf("writer's own leaf was removed by rollback: %v", err)
				}
			},
		},
		{
			name: "writer-write-failure",
			install: func(t *testing.T, _ string, st *rbPrepareState) {
				opencodePrivateWriteHook = func(file *os.File) error {
					st.writer = file
					return ErrUnavailable
				}
			},
			verify: func(t *testing.T, root, plugin string, st *rbPrepareState) {
				if st.writer == nil {
					t.Fatal("no writer descriptor was captured")
				}
				rbAssertClosed(t, []*os.File{st.writer})
				rbAssertAbsent(t, plugin)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := ocTestRoot(t)
			plugin := filepath.Join(root, opencodePluginDir)
			launch := ocLaunch(t, root, "tui-ok")
			var st rbPrepareState
			opencodePrepareDirHook = func(stage string, file *os.File) {
				if file != nil {
					st.dirFile = file
				}
				if tc.onStage != nil {
					tc.onStage(t, root, plugin, stage, &st)
				}
			}
			opencodePrepareRollbackHook = func(created []ownedLeaf) {
				st.leaves = rbCapturedLeaves(created)
			}
			if tc.install != nil {
				tc.install(t, plugin, &st)
			}
			defer func() {
				opencodePrepareDirHook = nil
				opencodePrepareRollbackHook = nil
				opencodeDirStatHook = nil
				opencodePrivateStatHook = nil
				opencodePrivateWriteHook = nil
			}()

			r := &OpenCodeRuntime{launch: launch}
			if _, err := r.prepare(); err == nil {
				t.Fatal("a faulted preparation was reported as success")
			}
			if tc.name != "plugin-directory-open-refused" {
				if st.dirFile == nil {
					t.Fatal("no plugin directory descriptor was captured")
				}
				rbTrackFiles(t, st.dirFile)
				rbAssertClosed(t, []*os.File{st.dirFile})
				files := rbLeafFiles(t, st.leaves)
				rbTrackFiles(t, files...)
				rbAssertClosed(t, files)
			}
			if st.writer != nil {
				rbTrackFiles(t, st.writer)
				rbAssertClosed(t, []*os.File{st.writer})
			}
			tc.verify(t, root, plugin, &st)
		})
	}
}

func rbReadyBody(terminal, nonce string, pid int) []byte {
	return []byte(fmt.Sprintf(`{"version":%d,"terminal":%q,"nonce":%q,"pid":%d}`+"\n",
		Version, terminal, nonce, pid))
}

func TestOpenCodeReadyHandleClosedOnValidationFaults(t *testing.T) {
	cases := []struct {
		name  string
		fault func(string, []byte, *os.FileInfo, *error)
	}{
		{
			name: "invalid-mode",
			fault: func(path string, _ []byte, _ *os.FileInfo, err *error) {
				*err = os.Chmod(path, 0o644)
			},
		},
		{
			name: "invalid-body",
			fault: func(path string, _ []byte, _ *os.FileInfo, err *error) {
				*err = os.WriteFile(path, []byte("{bad"), 0o600)
			},
		},
		{
			name: "empty-body",
			fault: func(path string, _ []byte, _ *os.FileInfo, err *error) {
				*err = os.WriteFile(path, []byte{}, 0o600)
			},
		},
		{
			name: "oversized-body",
			fault: func(path string, _ []byte, _ *os.FileInfo, err *error) {
				*err = os.WriteFile(path, bytes.Repeat([]byte("x"), 4097), 0o600)
			},
		},
		{
			name: "inode-mismatch",
			fault: func(path string, body []byte, replacement *os.FileInfo, err *error) {
				if *err = os.Rename(path, path+"-original"); *err != nil {
					return
				}
				if *err = os.WriteFile(path, body, 0o600); *err != nil {
					return
				}
				*replacement, *err = os.Lstat(path)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := ocTestRoot(t)
			launch := ocLaunch(t, root, "tui-ok")
			path := filepath.Join(root, opencodeTUIReadyFile)
			body := rbReadyBody(launch.Terminal, launch.Nonce, 1234)
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			var file *os.File
			var replacement os.FileInfo
			var faultErr error
			opencodeReadyOpenHook = func(opened *os.File) {
				file = opened
				tc.fault(path, body, &replacement, &faultErr)
			}
			defer func() { opencodeReadyOpenHook = nil }()

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			r := &OpenCodeRuntime{
				launch: launch,
				tui:    &exec.Cmd{Process: &os.Process{Pid: 1234}},
			}
			if err := r.awaitReady(ctx, context.Background(), time.Now()); err != ErrInvalid {
				t.Fatalf("validate fault err=%v, want ErrInvalid", err)
			}
			if faultErr != nil {
				t.Fatalf("fault injection: %v", faultErr)
			}
			if file == nil {
				t.Fatal("no readiness descriptor was captured")
			}
			rbTrackFiles(t, file)
			rbAssertClosed(t, []*os.File{file})
			if tc.name == "inode-mismatch" {
				rbAssertInode(t, path, replacement)
				if _, err := os.Lstat(path + "-original"); err != nil {
					t.Fatalf("original readiness leaf was removed: %v", err)
				}
			}
			if len(r.assets) != 0 || r.ready.PID != 0 {
				t.Fatalf("refused readiness was adopted: assets=%d ready=%+v", len(r.assets), r.ready)
			}
		})
	}
}

type rbRequestState struct {
	writer      *os.File
	pin         *os.File
	replacement os.FileInfo
	err         error
}

func TestOpenCodeRequestHandleClosedOnFailure(t *testing.T) {
	cases := []struct {
		name    string
		install func(*testing.T, string, *rbRequestState)
	}{
		{
			name: "non-regular-info",
			install: func(t *testing.T, path string, st *rbRequestState) {
				opencodeRequestStatHook = func(file *os.File) (os.FileInfo, error) {
					st.writer = file
					if err := os.Mkdir(path+"-entry", 0o700); err != nil {
						st.err = err
						return nil, err
					}
					info, err := os.Lstat(path + "-entry")
					if err != nil {
						st.err = err
					}
					return info, err
				}
			},
		},
		{
			name: "write-refused",
			install: func(t *testing.T, _ string, st *rbRequestState) {
				opencodeRequestWriteHook = func(*os.File) error { return ErrUnavailable }
			},
		},
		{
			name: "pin-mismatch",
			install: func(t *testing.T, path string, st *rbRequestState) {
				opencodeRequestPinHook = func(pin *os.File) (os.FileInfo, error) {
					st.pin = pin
					if err := os.Rename(path, path+"-original"); err != nil {
						st.err = err
						return nil, err
					}
					if err := os.WriteFile(path, []byte("contender\n"), 0o600); err != nil {
						st.err = err
						return nil, err
					}
					info, err := os.Lstat(path)
					st.replacement, st.err = info, err
					return info, err
				}
			},
		},
		{
			name: "writer-close-refused",
			install: func(t *testing.T, _ string, st *rbRequestState) {
				opencodeRequestPinHook = func(pin *os.File) (os.FileInfo, error) {
					st.pin = pin
					return nil, nil
				}
				opencodeRequestCloseHook = func(file *os.File) error {
					if err := file.Close(); err != nil {
						st.err = err
					}
					return ErrUnavailable
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := ocTestRoot(t)
			launch := ocLaunch(t, root, "tui-ok")
			path := filepath.Join(root, opencodeRequestFile)
			const tuiPID = 4242
			r := &OpenCodeRuntime{
				launch: launch,
				tui:    &exec.Cmd{Process: &os.Process{Pid: tuiPID}},
				ready: OpenCodeReady{
					Version: Version, Terminal: launch.Terminal, Nonce: launch.Nonce, PID: tuiPID,
				},
			}
			var st rbRequestState
			opencodeRequestOpenHook = func(file *os.File) { st.writer = file }
			tc.install(t, path, &st)
			defer func() {
				opencodeRequestOpenHook = nil
				opencodeRequestStatHook = nil
				opencodeRequestWriteHook = nil
				opencodeRequestPinHook = nil
				opencodeRequestCloseHook = nil
			}()

			if err := r.RequestExit(launch.Terminal, launch.Nonce, tuiPID); err != ErrInvalid {
				t.Fatalf("request fault err=%v, want ErrInvalid", err)
			}
			if st.err != nil {
				t.Fatalf("fault injection: %v", st.err)
			}
			if st.writer == nil {
				t.Fatal("no request writer was captured")
			}
			rbTrackFiles(t, st.writer)
			rbAssertClosed(t, []*os.File{st.writer})
			if st.pin != nil {
				rbTrackFiles(t, st.pin)
				rbAssertClosed(t, []*os.File{st.pin})
			}
			if r.requested || len(r.assets) != 0 {
				t.Fatalf("refused request was adopted: requested=%v assets=%d", r.requested, len(r.assets))
			}
			if tc.name == "pin-mismatch" {
				rbAssertInode(t, path, st.replacement)
				if _, err := os.Lstat(path + "-original"); err != nil {
					t.Fatalf("original request leaf was removed: %v", err)
				}
			} else {
				rbAssertAbsent(t, path)
			}
		})
	}
}

type rbCleanupState struct {
	file        *os.File
	replacement os.FileInfo
	err         error
}

func TestOpenCodeCleanupMarkerHandleClosedOnValidationFaults(t *testing.T) {
	cases := []struct {
		name  string
		fault func(string, *rbCleanupState)
	}{
		{
			name: "invalid-mode",
			fault: func(path string, st *rbCleanupState) {
				st.err = os.Chmod(path, 0o644)
			},
		},
		{
			name: "wrong-body",
			fault: func(path string, st *rbCleanupState) {
				st.err = os.WriteFile(path, []byte("bad\n"), 0o600)
			},
		},
		{
			name: "inode-mismatch",
			fault: func(path string, st *rbCleanupState) {
				if st.err = os.Rename(path, path+"-original"); st.err != nil {
					return
				}
				if st.err = os.WriteFile(path, []byte("done\n"), 0o600); st.err != nil {
					return
				}
				st.replacement, st.err = os.Lstat(path)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := ocTestRoot(t)
			path := filepath.Join(root, opencodeCleanupFile)
			if err := os.WriteFile(path, []byte("done\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var st rbCleanupState
			opencodeCleanupOpenHook = func(file *os.File) {
				st.file = file
				tc.fault(path, &st)
			}
			defer func() { opencodeCleanupOpenHook = nil }()

			if file := readOpenCodeCleanup(path); file != nil {
				t.Fatal("an invalid cleanup marker was accepted")
			}
			if st.err != nil {
				t.Fatalf("fault injection: %v", st.err)
			}
			if st.file == nil {
				t.Fatal("no cleanup marker descriptor was captured")
			}
			rbTrackFiles(t, st.file)
			rbAssertClosed(t, []*os.File{st.file})
			if tc.name == "inode-mismatch" {
				rbAssertInode(t, path, st.replacement)
				if _, err := os.Lstat(path + "-original"); err != nil {
					t.Fatalf("original cleanup marker was removed: %v", err)
				}
			}
		})
	}
}
