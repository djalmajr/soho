package localdb

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

const helperFlag = "--localdb-helper="

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], helperFlag) {
		os.Exit(helperMain(strings.TrimPrefix(os.Args[1], helperFlag), os.Args[2:]))
	}
	if err := os.Setenv("GORACE", "GORACE="+testenv.HostRaceOptions()); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func testEnv(t *testing.T) platform.Env {
	t.Helper()
	root := t.TempDir()
	env := platform.Env{"HOME": filepath.Join(root, "home"), "PATH": testenv.HostPath()}
	setState(env, filepath.Join(root, "state"))
	return env
}

// setState makes dir the per-user state folder of env, on every system.
func setState(env platform.Env, dir string) {
	env["XDG_STATE_HOME"] = dir
	env["LOCALAPPDATA"] = dir
}

// helperExe is the absolute path of this test binary: Windows does not run
// a program that is found relative to the current folder.
func helperExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func openEnv(t *testing.T, env platform.Env) *DB {
	t.Helper()
	db, err := Open(context.Background(), env, "test")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func pragmaValue(t *testing.T, db *sql.DB, pragma string) string {
	t.Helper()
	var v string
	if err := db.QueryRow("PRAGMA " + pragma).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", pragma, err)
	}
	return v
}

func TestPathUnixRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix path rules")
	}
	if got, err := Path(platform.Env{"XDG_STATE_HOME": "/x/state", "HOME": "/h"}); err != nil || got != "/x/state/soho/soho.db" {
		t.Fatalf("Path XDG: %q %v", got, err)
	}
	if got, err := Path(platform.Env{"XDG_STATE_HOME": "relative", "HOME": "/h"}); err != nil || got != "/h/.local/state/soho/soho.db" {
		t.Fatalf("Path relative XDG ignored: %q %v", got, err)
	}
	if _, err := Path(platform.Env{}); err == nil {
		t.Fatal("Path with no absolute home: want error")
	}
}

func TestOpenCreatesAndMigrates(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if v := pragmaValue(t, db.SQL(), "user_version"); v != "2" {
		t.Fatalf("user_version = %q, want 2", v)
	}
	if v := pragmaValue(t, db.SQL(), "application_id"); v != strconv.FormatInt(ApplicationID, 10) {
		t.Fatalf("application_id = %q, want %d", v, ApplicationID)
	}
	if v := pragmaValue(t, db.SQL(), "journal_mode"); v != "wal" {
		t.Fatalf("journal_mode = %q, want wal", v)
	}
	if v := pragmaValue(t, db.SQL(), "synchronous"); v != "1" {
		t.Fatalf("synchronous = %q, want 1 (NORMAL)", v)
	}
	if v := pragmaValue(t, db.SQL(), "foreign_keys"); v != "1" {
		t.Fatalf("foreign_keys = %q, want 1", v)
	}
	var busy int64
	if err := db.SQL().QueryRow("PRAGMA busy_timeout").Scan(&busy); err != nil || busy != 10000 {
		t.Fatalf("busy_timeout = %d %v, want 10000", busy, err)
	}
	var created string
	if err := db.SQL().QueryRow("SELECT value FROM meta WHERE key = 'version'").Scan(&created); err != nil {
		t.Fatalf("meta version row: %v", err)
	}
	if created == "" {
		t.Fatal("meta version row is empty")
	}
	path, err := Path(env)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("file mode: %v %v, want 0600", info, err)
		}
		if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("folder mode: %v %v, want 0700", info, err)
		}
	}
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE IF NOT EXISTS probe (id INTEGER PRIMARY KEY, v TEXT)")
		return err
	}); err != nil {
		t.Fatalf("Tx: %v", err)
	}
}

func TestOpenExistingIsIdempotent(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	_ = db.Close()
	db2 := openEnv(t, env)
	if v := pragmaValue(t, db2.SQL(), "user_version"); v != "2" {
		t.Fatalf("user_version = %q, want 2", v)
	}
}

func TestReadAbsent(t *testing.T) {
	env := testEnv(t)
	err := Read(context.Background(), env, func(context.Context, *sql.Tx) error { return nil })
	if !errors.Is(err, ErrAbsent) {
		t.Fatalf("Read err = %v, want ErrAbsent", err)
	}
	path, _ := Path(env)
	if _, err := os.Lstat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only open created the folder: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only open created the file: %v", err)
	}
}

func TestOpenNowrite(t *testing.T) {
	env := testEnv(t)
	env["SOHO_NOWRITE"] = "1"
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Open under NOWRITE err = %v, want ErrReadOnly", err)
	}
	path, _ := Path(env)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("NOWRITE Open created the file: %v", err)
	}
}

func TestReadHealthyAndNoWrite(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	_ = db.Close()
	path, _ := Path(env)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeStat, _ := os.Stat(path)
	sidecarsBefore := map[string]bool{}
	for _, suffix := range []string{"-wal", "-shm"} {
		_, err := os.Lstat(path + suffix)
		sidecarsBefore[suffix] = err == nil
	}
	var version string
	err = Read(context.Background(), env, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if version != "2" {
		t.Fatalf("user_version = %q, want 2", version)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterStat, _ := os.Stat(path)
	if !bytes.Equal(before, after) {
		t.Fatal("Read changed the file bytes")
	}
	if !beforeStat.ModTime().Equal(afterStat.ModTime()) {
		t.Fatal("Read changed the file mtime")
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_, err := os.Lstat(path + suffix)
		if err == nil && !sidecarsBefore[suffix] {
			t.Fatalf("Read created %s", suffix)
		}
	}
}

func TestNewerFileUnchanged(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if _, err := db.SQL().Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatalf("bump version: %v", err)
	}
	_ = db.Close()
	path, _ := Path(env)
	before, _ := os.ReadFile(path)
	beforeStat, _ := os.Stat(path)
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrNewer) {
		t.Fatalf("Open err = %v, want ErrNewer", err)
	}
	if err := Read(context.Background(), env, func(context.Context, *sql.Tx) error { return nil }); !errors.Is(err, ErrNewer) {
		t.Fatalf("Read err = %v, want ErrNewer", err)
	}
	after, _ := os.ReadFile(path)
	afterStat, _ := os.Stat(path)
	if !bytes.Equal(before, after) || !beforeStat.ModTime().Equal(afterStat.ModTime()) {
		t.Fatal("newer file changed under Open")
	}
}

func TestForeignTextFileUnchanged(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("this is not a database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrForeign) {
		t.Fatalf("Open err = %v, want ErrForeign", err)
	}
	if err := Read(context.Background(), env, func(context.Context, *sql.Tx) error { return nil }); !errors.Is(err, ErrForeign) {
		t.Fatalf("Read err = %v, want ErrForeign", err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "this is not a database\n" {
		t.Fatalf("foreign file changed: %q", data)
	}
}

func TestForeignSQLiteOtherApplicationID(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("CREATE TABLE other (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA application_id = 12345"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	before, _ := os.ReadFile(path)
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrForeign) {
		t.Fatalf("Open err = %v, want ErrForeign", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("foreign SQLite file changed under Open")
	}
}

func TestForeignSQLiteTablesWithoutApplicationID(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("CREATE TABLE other (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrForeign) {
		t.Fatalf("Open err = %v, want ErrForeign", err)
	}
}

func TestZeroByteFileIsNew(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db := openEnv(t, env)
	if v := pragmaValue(t, db.SQL(), "user_version"); v != "2" {
		t.Fatalf("user_version = %q, want 2", v)
	}
}

func TestSymlinkRefused(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(filepath.Dir(path), "target.db")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("Open err = %v, want ErrUnsafe", err)
	}
	if err := Read(context.Background(), env, func(context.Context, *sql.Tx) error { return nil }); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("Read err = %v, want ErrUnsafe", err)
	}
}

func TestCorruptFile(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := append([]byte("SQLite format 3\x00"), bytes.Repeat([]byte{0xff}, 256)...)
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open err = %v, want ErrCorrupt", err)
	}
}

func TestTxRollback(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("CREATE TABLE IF NOT EXISTS victim (id INTEGER PRIMARY KEY)"); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO victim (id) VALUES (1)"); err != nil {
			return err
		}
		return errors.New("abort")
	}); err == nil {
		t.Fatal("Tx returned nil for a failing fn")
	}
	var n int
	if err := db.SQL().QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name = 'victim'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("rolled-back transaction left its table")
	}
}

func TestFolderWithoutWritePermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not exist on Windows")
	}
	if os.Getuid() == 0 {
		t.Skip("root ignores permissions")
	}
	env := testEnv(t)
	dir, _ := Path(env)
	dir = filepath.Dir(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := Open(context.Background(), env, "test")
	if err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("Open err = %v, want a clear error with the path %s", err, dir)
	}
}

func TestPathWithSpaces(t *testing.T) {
	env := testEnv(t)
	setState(env, filepath.Join(t.TempDir(), "state with spaces"))
	db := openEnv(t, env)
	if v := pragmaValue(t, db.SQL(), "user_version"); v != "2" {
		t.Fatalf("user_version = %q, want 2", v)
	}
}

func TestExistingFolderKeepsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not exist on Windows")
	}
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = openEnv(t, env)
	if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("existing folder mode: %v %v, want 0755 kept", info, err)
	}
}

func TestSidecarModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not exist on Windows")
	}
	env := testEnv(t)
	db := openEnv(t, env)
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE IF NOT EXISTS side (id INTEGER PRIMARY KEY)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	path, _ := Path(env)
	for _, suffix := range []string{"-wal", "-shm"} {
		info, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v, want 0600", suffix, info.Mode().Perm())
		}
	}
}

// --- process helpers ---

func helperMain(mode string, args []string) int {
	env := platform.EnvFromOS()
	ctx := context.Background()
	switch mode {
	case "create":
		db, err := Open(ctx, env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "create: %v\n", err)
			return 1
		}
		return code(db.Close())
	case "claim":
		db, err := Open(ctx, env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "claim: %v\n", err)
			return 1
		}
		defer func() { _ = db.Close() }()
		who := "worker"
		if len(args) > 0 {
			who = args[0]
		}
		var taken int
		err = db.Tx(ctx, func(tx *sql.Tx) error {
			var id int
			if err := tx.QueryRow("SELECT id FROM work WHERE taken_by IS NULL ORDER BY id LIMIT 1").Scan(&id); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE work SET taken_by = ? WHERE id = ?", who, id); err != nil {
				return err
			}
			taken = id
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "claim tx: %v\n", err)
			return 1
		}
		fmt.Println(taken)
		return 0
	case "kill":
		db, err := Open(ctx, env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "kill: %v\n", err)
			return 1
		}
		if _, err := db.SQL().Exec("CREATE TABLE IF NOT EXISTS victim (id INTEGER PRIMARY KEY)"); err != nil {
			fmt.Fprintf(os.Stderr, "kill setup: %v\n", err)
			return 1
		}
		ready := ""
		if len(args) > 0 {
			ready = args[0]
		}
		if err := db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.Exec("INSERT INTO victim (id) VALUES (1)"); err != nil {
				return err
			}
			if ready != "" {
				if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
					return err
				}
			}
			time.Sleep(60 * time.Second)
			return nil
		}); err != nil {
			fmt.Fprintf(os.Stderr, "kill tx: %v\n", err)
			return 1
		}
		return code(db.Close())
	case "hold":
		// Open, begin a write transaction, signal readiness, and hold
		// the lock until the parent kills the process.
		db, err := Open(ctx, env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "hold: %v\n", err)
			return 1
		}
		if _, err := db.SQL().Exec("CREATE TABLE IF NOT EXISTS victim (id INTEGER PRIMARY KEY)"); err != nil {
			fmt.Fprintf(os.Stderr, "hold setup: %v\n", err)
			return 1
		}
		ready := ""
		if len(args) > 0 {
			ready = args[0]
		}
		if err := db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.Exec("INSERT INTO victim (id) VALUES (1)"); err != nil {
				return err
			}
			if ready != "" {
				if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
					return err
				}
			}
			time.Sleep(60 * time.Second)
			return nil
		}); err != nil {
			fmt.Fprintf(os.Stderr, "hold tx: %v\n", err)
			return 1
		}
		return code(db.Close())
	case "walwriter":
		// Open, create a table, signal readiness, then commit rows
		// in a loop until killed, so the parent's read-only opens
		// race a live writer.
		db, err := Open(ctx, env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "walwriter: %v\n", err)
			return 1
		}
		if _, err := db.SQL().Exec("CREATE TABLE IF NOT EXISTS rows (id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
			fmt.Fprintf(os.Stderr, "walwriter setup: %v\n", err)
			return 1
		}
		ready := ""
		if len(args) > 0 {
			ready = args[0]
		}
		if ready != "" {
			if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
				fmt.Fprintf(os.Stderr, "walwriter ready: %v\n", err)
				return 1
			}
		}
		for i := 1; i <= 200; i++ {
			if err := db.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec("INSERT INTO rows (id, v) VALUES (?, ?)", i, "payload")
				return err
			}); err != nil {
				fmt.Fprintf(os.Stderr, "walwriter tx %d: %v\n", i, err)
				return 1
			}
			time.Sleep(5 * time.Millisecond)
		}
		return code(db.Close())
	case "walcommit":
		// Open, commit a row, signal readiness, and stay open without
		// closing so the row stays in the -wal file. The parent kills
		// the process and reads the row read-only.
		db, err := Open(ctx, env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "walcommit: %v\n", err)
			return 1
		}
		if _, err := db.SQL().Exec("CREATE TABLE IF NOT EXISTS victim (id INTEGER PRIMARY KEY)"); err != nil {
			fmt.Fprintf(os.Stderr, "walcommit setup: %v\n", err)
			return 1
		}
		if err := db.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO victim (id) VALUES (1)")
			return err
		}); err != nil {
			fmt.Fprintf(os.Stderr, "walcommit tx: %v\n", err)
			return 1
		}
		ready := ""
		if len(args) > 0 {
			ready = args[0]
		}
		if ready != "" {
			if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
				fmt.Fprintf(os.Stderr, "walcommit ready: %v\n", err)
				return 1
			}
		}
		time.Sleep(60 * time.Second)
		return code(db.Close())
	}
	fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
	return 2
}

func code(err error) int {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	return 0
}

func childEnv(t *testing.T, env platform.Env) []string {
	t.Helper()
	out := testenv.CleanEnv(t)
	var filtered []string
	for _, kv := range out {
		key, _, _ := strings.Cut(kv, "=")
		if key == "HOME" || key == "XDG_STATE_HOME" || key == "XDG_DATA_HOME" || strings.EqualFold(key, "LOCALAPPDATA") {
			continue
		}
		filtered = append(filtered, kv)
	}
	for k, v := range env {
		if k == "PATH" {
			continue
		}
		filtered = append(filtered, k+"="+v)
	}
	return filtered
}

func runHelper(t *testing.T, env platform.Env, mode string, args ...string) (string, error) {
	t.Helper()
	argv := append([]string{helperFlag + mode}, args...)
	cmd := exec.Command(helperExe(t), argv...)
	cmd.Env = childEnv(t, env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		t.Fatalf("helper %s failed: %v: %s", mode, err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

func TestProcessesCreateFromAbsent(t *testing.T) {
	env := testEnv(t)
	var procs []*exec.Cmd
	var errs []error
	var logs []*bytes.Buffer
	for i := 0; i < 8; i++ {
		cmd := exec.Command(helperExe(t), helperFlag+"create")
		cmd.Env = childEnv(t, env)
		log := &bytes.Buffer{}
		cmd.Stderr = log
		logs = append(logs, log)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		procs = append(procs, cmd)
	}
	for _, cmd := range procs {
		errs = append(errs, cmd.Wait())
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent create %d failed: %v: %s", i, err, logs[i].String())
		}
	}
	db := openEnv(t, env)
	if v := pragmaValue(t, db.SQL(), "user_version"); v != "2" {
		t.Fatalf("user_version = %q, want 2", v)
	}
}

func TestProcessesClaimEachRowOnce(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("CREATE TABLE work (id INTEGER PRIMARY KEY, taken_by TEXT)"); err != nil {
			return err
		}
		for id := 1; id <= 8; id++ {
			if _, err := tx.Exec("INSERT INTO work (id) VALUES (?)", id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	type claimResult struct {
		out string
		err error
		log string
	}
	results := make(chan claimResult, 8)
	child := childEnv(t, env)
	for i := 0; i < 8; i++ {
		go func(i int) {
			cmd := exec.Command(helperExe(t), helperFlag+"claim", fmt.Sprintf("worker-%d", i))
			cmd.Env = child
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			results <- claimResult{out: strings.TrimSpace(stdout.String()), err: err, log: stderr.String()}
		}(i)
	}
	taken := map[int]int{}
	for i := 0; i < 8; i++ {
		res := <-results
		if res.err != nil {
			t.Fatalf("concurrent claim failed: %v: %s", res.err, res.log)
		}
		id, err := strconv.Atoi(res.out)
		if err != nil {
			t.Fatalf("claim printed %q: %v", res.out, err)
		}
		taken[id]++
	}
	if len(taken) != 8 {
		t.Fatalf("taken rows = %v, want each of 1..8 once", taken)
	}
	db = openEnv(t, env)
	var left int
	if err := db.SQL().QueryRow("SELECT COUNT(*) FROM work WHERE taken_by IS NULL").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d rows left untaken", left)
	}
}

func TestProcessKilledInWriteTransactionLeavesNothing(t *testing.T) {
	env := testEnv(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(helperExe(t), helperFlag+"kill", ready)
	cmd.Env = childEnv(t, env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("helper never signalled readiness: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	db := openEnv(t, env)
	var n int
	if err := db.SQL().QueryRow("SELECT COUNT(*) FROM victim").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("killed transaction left a row behind")
	}
}

func TestDSNPathEscaping(t *testing.T) {
	if got := dsnFor("/x/a?b#c%41/d.db", nil); !strings.Contains(got, "/x/a%3Fb%23c%2541/d.db") {
		t.Fatalf("dsnFor escaped: %s", got)
	}
	if got := dsnFor("C:/Users/u/soho.db", nil); !strings.HasPrefix(got, "file:///C:/Users/u/soho.db") {
		t.Fatalf("dsnFor drive: %s", got)
	}
	if got := dsnFor("//server/share/soho.db", nil); !strings.HasPrefix(got, "file:////server/share/soho.db") {
		t.Fatalf("dsnFor UNC: %s", got)
	}
	env := testEnv(t)
	name := "state?x#y%41 z"
	if runtime.GOOS == "windows" {
		name = "state#y%41 z" // a file name cannot hold ? there
	}
	setState(env, filepath.Join(t.TempDir(), name))
	db := openEnv(t, env)
	if v := pragmaValue(t, db.SQL(), "user_version"); v != "2" {
		t.Fatalf("user_version = %q, want 2", v)
	}
	path, _ := Path(env)
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("database not at the literal path %s: %v", path, err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(path)), "state")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escaped DSN opened a truncated file: %v", err)
	}
}

func TestOpenVersionStamped(t *testing.T) {
	env := testEnv(t)
	db, err := Open(context.Background(), env, "v9.9.9-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var got string
	if err := db.SQL().QueryRow("SELECT value FROM meta WHERE key = 'version'").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "v9.9.9-test" {
		t.Fatalf("meta.version = %q, want v9.9.9-test", got)
	}
}

func TestReadZeroByteIsAbsent(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Read(context.Background(), env, func(context.Context, *sql.Tx) error { return nil }); !errors.Is(err, ErrAbsent) {
		t.Fatalf("Read err = %v, want ErrAbsent", err)
	}
}

func TestReadNoTablesIsAbsent(t *testing.T) {
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Ping(); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if err := Read(context.Background(), env, func(context.Context, *sql.Tx) error { return nil }); !errors.Is(err, ErrAbsent) {
		t.Fatalf("Read err = %v, want ErrAbsent", err)
	}
}

func TestHeaderUnreadableIsNotForeign(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not exist on Windows")
	}
	if os.Getuid() == 0 {
		t.Skip("root reads files regardless of permission")
	}
	env := testEnv(t)
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	_, err := Open(context.Background(), env, "test")
	if errors.Is(err, ErrForeign) {
		t.Fatalf("unreadable header reported as foreign: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "cannot read the file header") {
		t.Fatalf("Open err = %v, want a header-read error", err)
	}
}

func TestClassifyErrBusyAndCorrupt(t *testing.T) {
	// SQLITE_BUSY from a real locked database.
	busyPath := filepath.Join(t.TempDir(), "busy.db")
	locker, err := sql.Open("sqlite", "file:"+busyPath+"?_busy_timeout=0&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Close() }()
	if _, err := locker.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	hold, err := locker.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback() }()
	other, err := sql.Open("sqlite", "file:"+busyPath+"?_busy_timeout=0&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	_, beginErr := other.Begin()
	if beginErr == nil {
		t.Fatal("second Begin succeeded against a held write lock")
	}
	if got := classifyErr("busy.db", "cannot begin a write transaction", beginErr); !errors.Is(got, ErrBusy) || errors.Is(got, ErrCorrupt) {
		t.Fatalf("classifyErr(busy) = %v, want ErrBusy only", got)
	}
	var busyDriver *sqlite.Error
	if !errors.As(classifyErr("busy.db", "cannot begin a write transaction", beginErr), &busyDriver) {
		t.Fatal("classifyErr(busy) does not carry the driver error")
	}
	// SQLITE_NOTADB from a text file.
	textPath := filepath.Join(t.TempDir(), "text.db")
	if err := os.WriteFile(textPath, []byte("not a database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+textPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	var v int
	queryErr := raw.QueryRow("SELECT COUNT(*) FROM sqlite_master").Scan(&v)
	if queryErr == nil {
		t.Fatal("query of a text file succeeded")
	}
	if got := classifyErr(textPath, "cannot open the database", queryErr); !errors.Is(got, ErrCorrupt) {
		t.Fatalf("classifyErr(notadb) = %v, want ErrCorrupt", got)
	}
	var notADBDriver *sqlite.Error
	if !errors.As(classifyErr(textPath, "cannot open the database", queryErr), &notADBDriver) {
		t.Fatal("classifyErr(notadb) does not carry the driver error")
	}
	if got := classifyErr("x.db", "cannot open the database", context.DeadlineExceeded); !errors.Is(got, context.DeadlineExceeded) || errors.Is(got, ErrCorrupt) {
		t.Fatalf("classifyErr(deadline) = %v, want context.DeadlineExceeded only", got)
	}
}

func TestApplyMigrationNewerCheckedFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "newer.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA application_id = " + strconv.FormatInt(ApplicationID, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	db, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := applyMigration(context.Background(), db, path, "test", migrations[0]); !errors.Is(err, ErrNewer) {
		t.Fatalf("applyMigration err = %v, want ErrNewer", err)
	}
}

func TestTxAgainstHeldWriteLockIsNotCorrupt(t *testing.T) {
	env := testEnv(t)
	db, err := Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(helperExe(t), helperFlag+"hold", ready)
	cmd.Env = childEnv(t, env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("hold helper never signalled readiness: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	txErr := db.Tx(ctx, func(tx *sql.Tx) error { return nil })
	_ = db.Close()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if txErr == nil {
		t.Fatal("Tx succeeded against a held write lock")
	}
	if errors.Is(txErr, ErrCorrupt) {
		t.Fatalf("busy Tx reported as corrupt: %v", txErr)
	}
	if !errors.Is(txErr, context.DeadlineExceeded) {
		t.Fatalf("Tx err = %v, want context.DeadlineExceeded", txErr)
	}
	if strings.Contains(txErr.Error(), "move it away") || strings.Contains(txErr.Error(), "remove") {
		t.Fatalf("busy error tells the user to move or remove the file: %v", txErr)
	}
}

func TestReadRacesLiveWriter(t *testing.T) {
	env := testEnv(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(helperExe(t), helperFlag+"walwriter", ready)
	cmd.Env = childEnv(t, env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("walwriter never signalled readiness: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		err := Read(context.Background(), env, func(ctx context.Context, tx *sql.Tx) error {
			var n int
			return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM rows").Scan(&n)
		})
		if err != nil && !errors.Is(err, ErrBusy) {
			t.Errorf("read %d against a live writer: %v", i, err)
		}
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

func TestProbeDoesNotCheckpointPendingWAL(t *testing.T) {
	env := testEnv(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(helperExe(t), helperFlag+"walcommit", ready)
	cmd.Env = childEnv(t, env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("walcommit helper never signalled readiness: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	path, _ := Path(env)
	raw, err := sql.Open("sqlite", "file:"+path+"?_busy_timeout=10000")
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA user_version = 3"); err != nil {
		_ = raw.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	_ = raw.Close()
	before, _ := os.ReadFile(path)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	_, err = Open(context.Background(), env, "test")
	if !errors.Is(err, ErrNewer) {
		t.Fatalf("Open err = %v, want ErrNewer", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("probe changed the main file bytes (a pending -wal was checkpointed)")
	}
}

func TestCheckIdentityOneSnapshot(t *testing.T) {
	// The identity reads one snapshot: a migration committed by another
	// connection between the first and the later queries must not turn a
	// claimable file foreign.
	path := filepath.Join(t.TempDir(), "snapshot.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Ping(); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA journal_mode = WAL"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	ro, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_busy_timeout=10000")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	identityQueryHook = func() {
		// Commit the first migration on a second connection, between
		// the identity queries of the open read transaction.
		w, err := sql.Open("sqlite", "file:"+path+"?_busy_timeout=10000&_txlock=immediate")
		if err != nil {
			t.Errorf("hook open: %v", err)
			return
		}
		defer func() { _ = w.Close() }()
		tx, err := w.Begin()
		if err != nil {
			t.Errorf("hook begin: %v", err)
			return
		}
		if _, err := tx.Exec("CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"); err != nil {
			t.Errorf("hook create: %v", err)
			return
		}
		if _, err := tx.Exec("INSERT INTO meta (key, value) VALUES ('version', 'test')"); err != nil {
			t.Errorf("hook insert: %v", err)
			return
		}
		if _, err := tx.Exec("PRAGMA application_id = " + strconv.FormatInt(ApplicationID, 10)); err != nil {
			t.Errorf("hook stamp: %v", err)
			return
		}
		if _, err := tx.Exec("PRAGMA user_version = 1"); err != nil {
			t.Errorf("hook version: %v", err)
			return
		}
		if err := tx.Commit(); err != nil {
			t.Errorf("hook commit: %v", err)
		}
	}
	t.Cleanup(func() { identityQueryHook = nil })
	if err := checkIdentity(context.Background(), ro, path, false); err != nil {
		t.Fatalf("checkIdentity with a migration committed between queries: %v", err)
	}
}

func TestReadRetriesWhenFnWrites(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("CREATE TABLE rows (id INTEGER PRIMARY KEY)"); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO rows (id) VALUES (1)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	path, _ := Path(env)
	runs := 0
	var seen int
	err := Read(context.Background(), env, func(ctx context.Context, tx *sql.Tx) error {
		runs++
		if runs == 1 {
			// Another connection writes and commits during the first
			// run: the snapshot must not count, so Read retries.
			w, err := sql.Open("sqlite", "file:"+path+"?_busy_timeout=10000&_txlock=immediate")
			if err != nil {
				return err
			}
			defer func() { _ = w.Close() }()
			wtx, err := w.Begin()
			if err != nil {
				return err
			}
			if _, err := wtx.Exec("INSERT INTO rows (id) VALUES (2)"); err != nil {
				return err
			}
			if err := wtx.Commit(); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM rows").Scan(&seen)
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if runs != 2 {
		t.Fatalf("fn ran %d times, want 2 (first run discarded)", runs)
	}
	if seen != 2 {
		t.Fatalf("second run saw %d rows, want 2", seen)
	}
}

func TestReadDoesNotPrintDriverText(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE SECRET_NAME (id INTEGER PRIMARY KEY)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	path, _ := Path(env)
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA writable_schema = ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("UPDATE sqlite_master SET rootpage = 9999 WHERE name = 'SECRET_NAME'"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA writable_schema = OFF"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	// Precondition: the driver itself names the table in its error.
	probe, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	probeErr := probe.QueryRow("SELECT COUNT(*) FROM SECRET_NAME").Scan(&n)
	_ = probe.Close()
	if probeErr == nil || !strings.Contains(probeErr.Error(), "SECRET_NAME") {
		t.Fatalf("precondition: driver error should name SECRET_NAME, got %v", probeErr)
	}
	err = Read(context.Background(), env, func(context.Context, *sql.Tx) error { return nil })
	if err == nil {
		t.Fatal("Read succeeded against a damaged schema")
	}
	if strings.Contains(err.Error(), "SECRET_NAME") {
		t.Fatalf("Read error prints driver text naming the table: %v", err)
	}
	var de *sqlite.Error
	if !errors.As(err, &de) {
		t.Fatalf("Read error %v does not carry the driver error", err)
	}
}

func TestReadPendingWAL(t *testing.T) {
	env := testEnv(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(helperExe(t), helperFlag+"walcommit", ready)
	cmd.Env = childEnv(t, env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("walcommit helper never signalled readiness: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	var n int
	err := Read(context.Background(), env, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM victim").Scan(&n)
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if n != 1 {
		t.Fatalf("read saw %d committed rows in the pending -wal, want 1", n)
	}
}

// A second process that writes and closes during every run spoils every run:
// Read must give up with ErrBusy.
func TestReadGivesUpWhenFileKeepsChanging(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE rows (id INTEGER PRIMARY KEY, v BLOB)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	runs := 0
	err := Read(context.Background(), env, func(context.Context, *sql.Tx) error {
		runs++
		w, err := Open(context.Background(), env, "test")
		if err != nil {
			return err
		}
		if err := w.Tx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO rows (v) VALUES (zeroblob(9000))")
			return err
		}); err != nil {
			return err
		}
		return w.Close()
	})
	if !errors.Is(err, ErrBusy) || runs != 3 {
		t.Fatalf("Read = %v after %d runs, want ErrBusy after 3", err, runs)
	}
}

// An error that fn returns is classified: running out of time is not damage,
// and the text of SQLite is not printed.
func TestReadClassifiesErrorOfFn(t *testing.T) {
	env := testEnv(t)
	_ = openEnv(t, env).Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := Read(ctx, env, func(ctx context.Context, tx *sql.Tx) error {
		cancel()
		_, err := tx.QueryContext(ctx, "PRAGMA quick_check")
		return err
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrCorrupt) || strings.Contains(err.Error(), "move") {
		t.Fatalf("cancelled read = %v, want context.Canceled and no advice to move the file", err)
	}
	err = Read(context.Background(), env, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "SELECT * FROM SECRET_NAME")
		return err
	})
	if err == nil || strings.Contains(err.Error(), "SECRET_NAME") {
		t.Fatalf("read of an absent table = %v, want an error without the name", err)
	}
}

// leaveWALWithoutSHM puts at the path of env a copy of a database whose last
// commit is only in its -wal, without the -shm.
func leaveWALWithoutSHM(t *testing.T, env platform.Env, applicationID int) string {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source.db")
	w, err := sql.Open("sqlite", "file:"+source+"?_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	w.SetMaxOpenConns(1)
	for _, q := range []string{
		"CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)",
		"PRAGMA application_id = " + strconv.Itoa(applicationID),
		"PRAGMA user_version = 2",
		"PRAGMA wal_checkpoint(TRUNCATE)",
		"INSERT INTO meta (key, value) VALUES ('only', 'in the -wal')",
	} {
		if _, err := w.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	path, _ := Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal"} {
		if err := copyFile(source+suffix, path+suffix); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// folderState gives the name and the bytes of every file in the folder.
func folderState(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var state strings.Builder
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&state, "%s %x\n", e.Name(), data)
	}
	return state.String()
}

func TestReadWALWithoutSHMCreatesNothing(t *testing.T) {
	env := testEnv(t)
	env["SOHO_NOWRITE"] = "1"
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	path := leaveWALWithoutSHM(t, env, ApplicationID)
	before := folderState(t, filepath.Dir(path))
	var value string
	err := Read(context.Background(), env, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'only'").Scan(&value)
	})
	if err != nil || value != "in the -wal" {
		t.Fatalf("Read = %q, %v, want the row of the -wal", value, err)
	}
	if after := folderState(t, filepath.Dir(path)); after != before {
		t.Fatalf("Read changed the state folder:\nbefore %.200s\nafter %.200s", before, after)
	}
	if left := folderState(t, tmp); left != "" {
		t.Fatalf("Read left files in the temporary folder: %.200s", left)
	}
}

func TestOpenForeignWALWithoutSHMCreatesNothing(t *testing.T) {
	env := testEnv(t)
	path := leaveWALWithoutSHM(t, env, 12345)
	before := folderState(t, filepath.Dir(path))
	if _, err := Open(context.Background(), env, "test"); !errors.Is(err, ErrForeign) {
		t.Fatalf("Open = %v, want ErrForeign", err)
	}
	if after := folderState(t, filepath.Dir(path)); after != before {
		t.Fatalf("Open changed the folder of a foreign database:\nbefore %.200s\nafter %.200s", before, after)
	}
}

// Close leaves an empty -wal and the -shm. Without them, a read that meets a
// closing writer would create them again.
func TestCloseKeepsSidecars(t *testing.T) {
	env := testEnv(t)
	db := openEnv(t, env)
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE rows (id INTEGER PRIMARY KEY)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	path, _ := Path(env)
	if info, err := os.Lstat(path + "-wal"); err != nil || info.Size() != 0 {
		t.Fatalf("-wal after Close = %v, %v, want an empty file", info, err)
	}
	if _, err := os.Lstat(path + "-shm"); err != nil {
		t.Fatalf("-shm after Close: %v, want it kept", err)
	}
}

// Another connection that opens and closes without a commit changes no
// data: one run of fn is enough.
func TestReadIgnoresOpenAndCloseWithoutCommit(t *testing.T) {
	env := testEnv(t)
	path := func() string { p, _ := Path(env); return p }()
	_ = openEnv(t, env).Close()
	for _, persist := range []bool{true, false} {
		if !persist {
			for _, suffix := range []string{"-wal", "-shm"} {
				if err := os.Remove(path + suffix); err != nil {
					t.Fatal(err)
				}
			}
		}
		runs := 0
		if err := Read(context.Background(), env, func(context.Context, *sql.Tx) error {
			runs++
			w, err := Open(context.Background(), env, "test")
			if err != nil {
				return err
			}
			return w.Close()
		}); err != nil || runs != 1 {
			t.Fatalf("Read = %v after %d runs (sidecars at the start: %v), want one good run", err, runs, persist)
		}
	}
}

// A large commit does not leave a large -wal behind: the first commit after
// its checkpoint cuts the file to the limit, while the database stays open.
func TestWALIsCutAfterLargeCommit(t *testing.T) {
	const limit = 1 << 20
	env := testEnv(t)
	db := openEnv(t, env)
	if v := pragmaValue(t, db.SQL(), "journal_size_limit"); v != strconv.Itoa(limit) {
		t.Fatalf("journal_size_limit = %q, want %d", v, limit)
	}
	path, _ := Path(env)
	walAfter := func(query string) int64 {
		t.Helper()
		if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(query)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	walAfter("CREATE TABLE rows (v BLOB)")
	if size := walAfter("INSERT INTO rows VALUES (zeroblob(8388608))"); size <= limit {
		t.Fatalf("-wal after the large commit = %d bytes, want more than %d for this test to prove anything", size, limit)
	}
	if size := walAfter("INSERT INTO rows VALUES (1)"); size > limit {
		t.Fatalf("-wal after the next commit = %d bytes, want at most %d", size, limit)
	}
}

// A real format 1 file migrates to format 2 and keeps its rows: the meta
// table survives and the tasks tables appear.
func TestOpenMigratesFormat1File(t *testing.T) {
	env := testEnv(t)
	path, err := Path(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)",
		"INSERT INTO meta (key, value) VALUES ('version', 'v1-test')",
		"INSERT INTO meta (key, value) VALUES ('probe', 'keep me')",
		"PRAGMA application_id = " + strconv.FormatInt(ApplicationID, 10),
		"PRAGMA user_version = 1",
	} {
		if _, err := raw.Exec(q); err != nil {
			_ = raw.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db := openEnv(t, env)
	if v := pragmaValue(t, db.SQL(), "user_version"); v != "2" {
		t.Fatalf("user_version after migration = %q, want 2", v)
	}
	var probe string
	if err := db.SQL().QueryRow("SELECT value FROM meta WHERE key = 'probe'").Scan(&probe); err != nil || probe != "keep me" {
		t.Fatalf("meta probe row = %q, %v, want it kept", probe, err)
	}
	for _, name := range []string{"tasks", "task_needs"} {
		var n int
		if err := db.SQL().QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s present = %v, %v, want 1", name, n, err)
		}
	}
	var indexes int
	if err := db.SQL().QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN ('tasks_holder_idx', 'tasks_project_idx', 'tasks_project_key_idx')").Scan(&indexes); err != nil || indexes != 3 {
		t.Fatalf("tasks indexes = %v, %v, want 3", indexes, err)
	}
	var keyColumn int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = 'key' AND type = 'TEXT' AND "notnull" = 1`).Scan(&keyColumn); err != nil || keyColumn != 1 {
		t.Fatalf("tasks key column present = %v, %v, want 1", keyColumn, err)
	}
	// The outcome/state check refuses a done task without an outcome.
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO tasks (project, title, state, outcome) VALUES ('/p', 't', 'done', '')")
		return err
	}); err == nil {
		t.Fatal("insert of a done task without an outcome succeeded")
	}
}

// An SQLite error inside a write transaction is classified as in Read: its
// text, which can hold names from the file, is not printed. An error of the
// caller comes back as it is.
func TestTxClassifiesErrorOfFn(t *testing.T) {
	db := openEnv(t, testEnv(t))
	err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO secret_name VALUES (1)")
		return err
	})
	var de *sqlite.Error
	if !errors.As(err, &de) {
		t.Fatalf("the driver error is not reachable: %v", err)
	}
	if strings.Contains(err.Error(), "secret_name") || !strings.Contains(err.Error(), "cannot write to the database") {
		t.Fatalf("message = %q", err)
	}
	own := errors.New("own error")
	if err := db.Tx(context.Background(), func(*sql.Tx) error { return own }); err != own {
		t.Fatalf("error of the caller = %v, want it unchanged", err)
	}
}
