package doctor

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func localDBDoctorEnv(t *testing.T) platform.Env {
	t.Helper()
	root := t.TempDir()
	return platform.Env{
		"HOME":           filepath.Join(root, "home"),
		"XDG_STATE_HOME": filepath.Join(root, "state"),
		"LOCALAPPDATA":   filepath.Join(root, "state"),
		"PATH":           testenv.HostPath(),
	}
}

func runDoctorLocalDB(env platform.Env) (string, *Say) {
	var out bytes.Buffer
	s := &Say{Out: &out}
	doctorLocalDB(env, s)
	return out.String(), s
}

func TestDoctorLocalDBAbsentIsSilent(t *testing.T) {
	env := localDBDoctorEnv(t)
	out, s := runDoctorLocalDB(env)
	if out != "" || s.OK != 0 || s.Warn != 0 {
		t.Fatalf("absent: out=%q ok=%d warn=%d, want silent", out, s.OK, s.Warn)
	}
	path, _ := localdb.Path(env)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("doctor created the database: %v", err)
	}
}

func TestDoctorLocalDBHealthy(t *testing.T) {
	env := localDBDoctorEnv(t)
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	path, _ := localdb.Path(env)
	out, s := runDoctorLocalDB(env)
	want := "ok     local database: ok: " + path + "\n"
	if out != want || s.OK != 1 || s.Warn != 0 {
		t.Fatalf("healthy: out=%q ok=%d warn=%d, want %q", out, s.OK, s.Warn, want)
	}
}

func TestDoctorLocalDBHealthyUnderNowrite(t *testing.T) {
	env := localDBDoctorEnv(t)
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	env["SOHO_NOWRITE"] = "1"
	out, _ := runDoctorLocalDB(env)
	if out == "" || strings.Contains(out, "warn") {
		t.Fatalf("NOWRITE healthy: out=%q", out)
	}
}

func TestDoctorLocalDBForeign(t *testing.T) {
	env := localDBDoctorEnv(t)
	path, _ := localdb.Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, s := runDoctorLocalDB(env)
	want := "warn   localdb: file is not a soho database: " + path + ": it is not an SQLite database; move it away and run soho again\n"
	if out != want || s.Warn != 1 {
		t.Fatalf("foreign: out=%q warn=%d, want %q", out, s.Warn, want)
	}
}

func TestDoctorLocalDBZeroByteIsSilent(t *testing.T) {
	env := localDBDoctorEnv(t)
	path, _ := localdb.Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, s := runDoctorLocalDB(env)
	if out != "" || s.OK != 0 || s.Warn != 0 {
		t.Fatalf("zero-byte: out=%q ok=%d warn=%d, want silent", out, s.OK, s.Warn)
	}
}

func TestDoctorLocalDBDamagedPage(t *testing.T) {
	env := localDBDoctorEnv(t)
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Tx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("CREATE TABLE rows (id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
			return err
		}
		for i := 1; i <= 500; i++ {
			if _, err := tx.Exec("INSERT INTO rows (id, v) VALUES (?, ?)", i, "payload"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	path, _ := localdb.Path(env)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) <= 4096 {
		t.Fatalf("database file too small (%d bytes) to damage page 2", len(data))
	}
	for i := 4096; i < 4112 && i < len(data); i++ {
		data[i] = 0xff
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	out, s := runDoctorLocalDB(env)
	want := "warn   localdb: database file is corrupt: " + path + ": cannot read the database: the database file is damaged; keep a copy of the file first, then move it away and run soho again\n"
	if out != want || s.Warn != 1 {
		t.Fatalf("damaged: out=%q warn=%d, want %q", out, s.Warn, want)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("doctor changed the damaged file")
	}
}

func TestDoctorLocalDBNewer(t *testing.T) {
	env := localDBDoctorEnv(t)
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	path, _ := localdb.Path(env)
	out, s := runDoctorLocalDB(env)
	want := "warn   localdb: database file is of a newer soho version: " + path + ": format version 2 is newer than this soho supports (1); upgrade soho and run it again\n"
	if out != want || s.Warn != 1 {
		t.Fatalf("newer: out=%q warn=%d, want %q", out, s.Warn, want)
	}
}

// quick_check finds nothing wrong in a file without the meta table: the
// warning gives the real cause and does not blame quick_check.
func TestDoctorLocalDBMissingMeta(t *testing.T) {
	env := localDBDoctorEnv(t)
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec("DROP TABLE meta"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	path, _ := localdb.Path(env)
	out, s := runDoctorLocalDB(env)
	want := "warn   localdb: database file is corrupt: " + path + ": the meta table is missing; keep a copy of the file first, then move it away and run soho again\n"
	if out != want || s.Warn != 1 {
		t.Fatalf("missing meta: out=%q warn=%d, want %q", out, s.Warn, want)
	}
}
