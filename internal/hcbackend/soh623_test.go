package hcbackend

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/transport"
)

// SOH-623 stage b: declared read-only paths inside the writable worktree.
// These tests drive the real backend.Start against the fake Core, like the
// SOH-560 jail tests, and assert the refusal (before any terminal) or the
// exact jail argv segment.

func soh623Write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func soh623Launch(t *testing.T, f jailFixture, paths []string) (transport.Reply[string], *fakeRPCConn) {
	t.Helper()
	stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, conn := f.readyEnv(t)
	start := jailStart(f)
	start.WorkerJail.ReadOnlyPaths = paths
	rep := newBackend(env, conn).Start(context.Background(), start, transport.Call{})
	return rep, conn
}

func soh623Refused(t *testing.T, rep transport.Reply[string], conn *fakeRPCConn) {
	t.Helper()
	if rep.Err == nil || rep.Err.Kind != transport.FailureCommand || rep.Err.Message != "worker jail launch is invalid" {
		t.Fatalf("rep: %+v", rep)
	}
	if conn.getConnectCount() != 0 {
		t.Fatal("refused read-only path reached terminal.run")
	}
}

func TestSoh623RefusesReadOnlyPathsOutsideAdmission(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	base := filepath.Dir(f.worktree)
	insideFile := filepath.Join(f.worktree, "gate", "script.sh")
	soh623Write(t, insideFile)
	soh623Write(t, filepath.Join(base, "outside.txt"))
	soh623Write(t, filepath.Join(f.gitDir, "config"))
	soh623Write(t, filepath.Join(f.worktree, "real.txt"))
	if err := os.Symlink(filepath.Join(f.worktree, "real.txt"), filepath.Join(f.worktree, "link.txt")); err != nil {
		t.Fatal(err)
	}
	mkdirAll(t, filepath.Join(f.worktree, "realdir"))
	if err := os.Symlink(filepath.Join(f.worktree, "realdir"), filepath.Join(f.worktree, "linkdir")); err != nil {
		t.Fatal(err)
	}
	var many []string
	for i := range 257 {
		path := filepath.Join(f.worktree, "many", fmt.Sprintf("f%03d.txt", i))
		soh623Write(t, path)
		many = append(many, path)
	}
	cases := []struct {
		name  string
		paths []string
	}{
		{"outside cwd", []string{filepath.Join(base, "outside.txt")}},
		{"cwd itself", []string{f.worktree}},
		{"symlink file", []string{filepath.Join(f.worktree, "link.txt")}},
		{"symlink dir", []string{filepath.Join(f.worktree, "linkdir")}},
		{"missing path", []string{filepath.Join(f.worktree, "absent.txt")}},
		{"inside git metadata", []string{filepath.Join(f.gitDir, "config")}},
		{"git metadata dir itself", []string{f.gitDir}},
		{"duplicate", []string{insideFile, insideFile}},
		{"257 paths", many},
		{"relative path", []string{filepath.Join("gate", "script.sh")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep, conn := soh623Launch(t, f, tc.paths)
			soh623Refused(t, rep, conn)
		})
	}
}

func TestSoh623AdmitsReadOnlyFileAndDirInsideWorktree(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	file := filepath.Join(f.worktree, "gate", "script.sh")
	dir := filepath.Join(f.worktree, "acceptance")
	soh623Write(t, file)
	mkdirAll(t, dir)
	rep, conn := soh623Launch(t, f, []string{file, dir})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	tokens := jailRunTokens(t, conn)
	for _, want := range []string{file, dir} {
		count := 0
		for i, token := range tokens {
			if token == "--map" && i+1 < len(tokens) && tokens[i+1] == want {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("--map %s appears %d times in %q", want, count, tokens)
		}
	}
}

func TestSoh623AdmitsExactly256ReadOnlyPaths(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	var paths []string
	for i := range 256 {
		path := filepath.Join(f.worktree, "many", fmt.Sprintf("f%03d.txt", i))
		soh623Write(t, path)
		paths = append(paths, path)
	}
	rep, conn := soh623Launch(t, f, paths)
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	if conn.getConnectCount() == 0 {
		t.Fatal("256 admitted paths never reached terminal.run")
	}
}

func TestSoh623MapsReadOnlyPathsAfterWorktreeRwMapSorted(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	aDir := filepath.Join(f.worktree, "ro-a")
	mFile := filepath.Join(f.worktree, "ro-m.txt")
	zFile := filepath.Join(f.worktree, "ro-z.txt")
	mkdirAll(t, aDir)
	soh623Write(t, mFile)
	soh623Write(t, zFile)
	// Deliberately unsorted input: the argv must come out sorted.
	rep, conn := soh623Launch(t, f, []string{zFile, mFile, aDir})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	tokens := jailRunTokens(t, conn)
	at := -1
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] == "--rw-map" && tokens[i+1] == f.worktree {
			at = i
			break
		}
	}
	if at < 0 {
		t.Fatalf("no worktree --rw-map in %q", tokens)
	}
	want := []string{
		"--rw-map", f.worktree,
		"--map", aDir,
		"--map", mFile,
		"--map", zFile,
		"--rw-map", f.session,
		"--rw-map", f.report,
	}
	if at+len(want) > len(tokens) || !reflect.DeepEqual(tokens[at:at+len(want)], want) {
		t.Fatalf("argv segment after the worktree --rw-map wrong:\n got %q\nwant segment %q (full %q)", tokens[at:min(at+len(want), len(tokens))], want, tokens)
	}
	// The pre-existing read-only grants keep their place before the
	// writable mappings, exactly as without declared paths (E4).
	for i, token := range tokens {
		if token == "--map" && i+1 < len(tokens) && tokens[i+1] == f.gitDir && i > at {
			t.Fatalf("git metadata map moved after the worktree --rw-map: %q", tokens)
		}
	}
}
