// Package localdb is soho's one local SQLite database, one file per user and
// machine, in the per-user state folder the once and queue packages use.
package localdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"modernc.org/sqlite"

	"github.com/djalmajr/soho/internal/platform"
)

// ApplicationID marks a database file as soho's. A file whose
// application_id is another value is another program's, and a file with no
// application_id and tables is not claimed.
const ApplicationID = 0x534F484F

// CurrentVersion is the newest format version this build migrates to.
const CurrentVersion = 2

// SQLite primary result codes, used to classify driver errors. The primary
// code is code & 0xff of the driver's code.
const (
	sqliteBusy     = 5  // SQLITE_BUSY
	sqliteLocked   = 6  // SQLITE_LOCKED
	sqliteCorrupt  = 11 // SQLITE_CORRUPT
	sqliteNotADB   = 26 // SQLITE_NOTADB
	sqliteFull     = 13 // SQLITE_FULL
	sqliteIOErr    = 10 // SQLITE_IOERR
	sqlitePerm     = 3  // SQLITE_PERM
	sqliteCantOpen = 14 // SQLITE_CANTOPEN
	sqliteReadOnly = 8  // SQLITE_READONLY
	sqliteNoMem    = 7  // SQLITE_NOMEM
)

var (
	// ErrAbsent is returned by Read when no database file exists, or when
	// the file is a zero-byte or unmigrated database left by a process
	// that died before the first migration.
	ErrAbsent = errors.New("localdb: database file is absent")
	// ErrNewer is returned when the file is of a newer soho format.
	ErrNewer = errors.New("localdb: database file is of a newer soho version")
	// ErrForeign is returned when the file is not a soho database.
	ErrForeign = errors.New("localdb: file is not a soho database")
	// ErrCorrupt is returned only when SQLite reports the file as corrupt
	// or not a database (SQLITE_CORRUPT, SQLITE_NOTADB on a file with the
	// header) or a check of a soho file fails.
	ErrCorrupt = errors.New("localdb: database file is corrupt")
	// ErrUnsafe is returned when the file or folder is a link or another user's.
	ErrUnsafe = errors.New("localdb: path is unsafe")
	// ErrReadOnly is returned by Open under SOHO_NOWRITE=1.
	ErrReadOnly = errors.New("localdb: read-only")
	// ErrBusy is returned when SQLite reports the database locked
	// (SQLITE_BUSY or SQLITE_LOCKED).
	ErrBusy = errors.New("localdb: database is locked")
)

// DB is one opened local database, for reading and writing.
type DB struct {
	sqlDB *sql.DB
	path  string
}

// Path resolves the database file for env: soho.db in the per-user state
// folder, $XDG_STATE_HOME/soho when it is absolute, else $HOME/.local/state/soho
// on Unix, and %LOCALAPPDATA%\soho, else %USERPROFILE%\.local\state\soho, on
// Windows.
func Path(env platform.Env) (string, error) {
	if runtime.GOOS == "windows" {
		if local := env.Get("LOCALAPPDATA"); local != "" && filepath.IsAbs(local) {
			return filepath.Join(local, "soho", "soho.db"), nil
		}
		if home := env.Get("USERPROFILE"); home != "" && filepath.IsAbs(home) {
			return filepath.Join(home, ".local", "state", "soho", "soho.db"), nil
		}
		return "", fmt.Errorf("localdb: cannot resolve the database path: set an absolute LOCALAPPDATA or USERPROFILE")
	}
	if xdg := env.Get("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "soho", "soho.db"), nil
	}
	if home := env.Get("HOME"); home != "" && filepath.IsAbs(home) {
		return filepath.Join(home, ".local", "state", "soho", "soho.db"), nil
	}
	return "", fmt.Errorf("localdb: cannot resolve the database path: set an absolute XDG_STATE_HOME or HOME")
}

// Open creates the folder and file when absent, migrates the file to the
// current format, and returns a handle for reading and writing. The version
// argument is recorded in meta.version for the file this call creates. It
// touches nothing under SOHO_NOWRITE=1, returning ErrReadOnly.
func Open(ctx context.Context, env platform.Env, version string) (*DB, error) {
	path, err := Path(env)
	if err != nil {
		return nil, err
	}
	if env.Get("SOHO_NOWRITE") == "1" {
		return nil, fmt.Errorf("%w: %s: SOHO_NOWRITE=1; remove SOHO_NOWRITE to create or migrate the database", ErrReadOnly, path)
	}
	if err := ensureStateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := checkExistingFile(path); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		if err := precreateFile(path); err != nil {
			if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
				// A racing process created the file: probe it as
				// for a file that already existed.
				if err := probeIdentity(ctx, path); err != nil {
					return nil, err
				}
				if err := narrowFile(path); err != nil {
					return nil, err
				}
			} else {
				return nil, err
			}
		}
	} else {
		// Validate identity on a read-only probe, so a foreign or newer
		// file is refused before any write or mode change reaches it.
		if err := probeIdentity(ctx, path); err != nil {
			return nil, err
		}
		if err := narrowFile(path); err != nil {
			return nil, err
		}
	}
	sqlDB := sql.OpenDB(writeConnector{dsnFor(path, url.Values{
		"_busy_timeout": {"10000"},
		"_synchronous":  {"NORMAL"},
		"_foreign_keys": {"on"},
		"_journal_mode": {"WAL"},
		"_txlock":       {"immediate"},
		"_pragma":       {"journal_size_limit(1048576)"},
	})})
	sqlDB.SetMaxOpenConns(1)
	if err := pingAndMigrate(ctx, sqlDB, path, version); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	if err := tightenSidecars(path); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return &DB{sqlDB: sqlDB, path: path}, nil
}

// writeConnector opens the connections of Open. They leave the -wal, empty,
// and the -shm in place when they close. SQLite would delete both, and a
// reader that arrives at that moment would create them again.
type writeConnector struct{ dsn string }

func (c writeConnector) Driver() driver.Driver { return &sqlite.Driver{} }

func (c writeConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.dsn)
	if err != nil {
		return nil, err
	}
	control, ok := conn.(sqlite.FileControl)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("the SQLite driver has no file control")
	}
	if _, err := control.FileControlPersistWAL("main", 1); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// Read opens the database read-only, checks its identity in one read
// transaction, runs fn in one read transaction, and closes. It creates and
// changes nothing in the state folder (stableRead has the details), and
// returns ErrAbsent when there is no file or when the file is a zero-byte
// or unmigrated database. It works under SOHO_NOWRITE=1.
//
// When another process writes during the read, the result of fn does not
// count, also when fn gave no error, and the read runs again; after 3 such
// runs Read returns ErrBusy. So fn can run more than once: it must not keep
// state between runs. An error of SQLite or of ctx that fn returns is
// reported as Read reports its own. Read closes the connection in every
// path, including when fn panics.
func Read(ctx context.Context, env platform.Env, fn func(context.Context, *sql.Tx) error) error {
	path, err := Path(env)
	if err != nil {
		return err
	}
	if err := checkReadOnlyFile(path); err != nil {
		return err
	}
	return stableRead(ctx, path, 3, 0, func(file string, immutable bool) error {
		return readOnce(ctx, path, file, immutable, fn)
	})
}

// stableRead calls read with a file and an open mode that create nothing
// in the state folder, at most runs times with pause between them:
//
//   - no pending -wal: the file itself, immutable;
//   - a -wal and its -shm: the file itself with mode=ro, which gives a
//     consistent snapshot, so one call is enough;
//   - a -wal without -shm, as a crash cleanup or a copy leaves it: SQLite
//     would create the -shm, so read gets a private temporary copy.
//
// In the first and the last case a write of another process during the call
// spoils the result, and the call runs again. In the second one nothing is
// created because soho never deletes the two files (writeConnector). Only
// a file of another program, which that program closes between this check
// and the open, can get them back, empty.
func stableRead(ctx context.Context, path string, runs int, pause time.Duration, read func(file string, immutable bool) error) error {
	for run := 0; run < runs; run++ {
		if run > 0 && pause > 0 {
			select {
			case <-ctx.Done():
				return classifyErr(path, "cannot finish the read", ctx.Err())
			case <-time.After(pause):
			}
		}
		before, hasSHM := stampFiles(path)
		var err error
		switch {
		case before.walSize == 0:
			err = read(path, true)
		case hasSHM:
			return read(path, false)
		default:
			err = readCopy(path, read)
		}
		if after, _ := stampFiles(path); after == before {
			return err
		}
	}
	return fmt.Errorf("%w: %s: another process kept writing during the read; run soho again", ErrBusy, path)
}

// fileStamps tells whether committed data changed between two looks. An
// empty -wal has none, so it counts like an absent one.
type fileStamps struct {
	size, mtime       int64
	walSize, walMtime int64
}

// stampFiles looks at the main file and its -wal, and tells whether the
// -shm exists.
func stampFiles(path string) (stamps fileStamps, hasSHM bool) {
	if info, err := os.Lstat(path); err == nil {
		stamps.size, stamps.mtime = info.Size(), info.ModTime().UnixNano()
	}
	if info, err := os.Lstat(path + "-wal"); err == nil && info.Size() > 0 {
		stamps.walSize, stamps.walMtime = info.Size(), info.ModTime().UnixNano()
	}
	_, err := os.Lstat(path + "-shm")
	return stamps, err == nil
}

// readCopy calls read with a copy of the main file and its -wal in a new
// temporary folder that only this user can open, and removes the folder.
func readCopy(path string, read func(file string, immutable bool) error) error {
	dir, err := os.MkdirTemp("", "soho-localdb-*")
	if err != nil {
		return fmt.Errorf("localdb: %s: cannot make a temporary copy to read: %w; run soho again", path, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "soho.db")
	for _, suffix := range []string{"", "-wal"} {
		if err := copyFile(path+suffix, file+suffix); err != nil {
			return fmt.Errorf("localdb: %s: cannot make a temporary copy to read: %w; run soho again", path, err)
		}
	}
	return read(file, false)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// readOnce opens file, which is path or a copy of it, read-only, checks its identity in one snapshot, and
// runs fn in one read transaction. The connection is closed and the
// transaction rolled back on every path, including when fn panics.
func readOnce(ctx context.Context, path, file string, immutable bool, fn func(context.Context, *sql.Tx) error) error {
	db, err := openReadOnlyConn(ctx, path, file, immutable)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := checkIdentity(ctx, db, path, true); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return classifyErr(path, "cannot begin a read transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(ctx, tx); err != nil {
		if ctx.Err() != nil {
			return classifyErr(path, "cannot finish the read", ctx.Err())
		}
		var de *sqlite.Error
		if errors.As(err, &de) {
			return classifyErr(path, "cannot read the database", err)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return classifyErr(path, "cannot commit a read transaction", err)
	}
	return nil
}

// checkReadOnlyFile refuses a link, a non-regular file, another user's
// file, or a non-empty file that is not an SQLite database, before any
// connection opens. A zero-byte file passes here and reads as ErrAbsent.
func checkReadOnlyFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s: no database file exists yet", ErrAbsent, path)
		}
		return classifyErr(path, "cannot inspect the file", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s: it is a symbolic link; move it away and run soho again", ErrUnsafe, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s: it is not a regular file; move it away and run soho again", ErrForeign, path)
	}
	if !ownedByCurrentUser(info) {
		return fmt.Errorf("%w: %s: it belongs to another user; move it away and run soho again", ErrUnsafe, path)
	}
	if info.Size() > 0 {
		ok, headerErr := hasSQLiteHeader(path)
		if headerErr != nil {
			return classifyErr(path, "cannot read the file header", headerErr)
		}
		if !ok {
			return fmt.Errorf("%w: %s: it is not an SQLite database; move it away and run soho again", ErrForeign, path)
		}
	}
	return nil
}

// openReadOnlyConn opens file read-only on a single connection. With
// immutable it reads the main file alone and creates no -wal or -shm;
// without it, SQLite creates the ones that are missing. Errors name path.
func openReadOnlyConn(ctx context.Context, path, file string, immutable bool) (*sql.DB, error) {
	params := url.Values{
		"mode":          {"ro"},
		"_busy_timeout": {"10000"},
		"_synchronous":  {"NORMAL"},
		"_foreign_keys": {"on"},
	}
	if immutable {
		params.Set("immutable", "1")
	}
	db, err := sql.Open("sqlite", dsnFor(file, params))
	if err != nil {
		return nil, classifyErr(path, "cannot open the database", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, classifyErr(path, "cannot open the database", err)
	}
	return db, nil
}

// Close closes the underlying handle.
func (d *DB) Close() error {
	if d == nil || d.sqlDB == nil {
		return nil
	}
	return d.sqlDB.Close()
}

// SQL returns the underlying handle for reads.
func (d *DB) SQL() *sql.DB { return d.sqlDB }

// Path returns the file this handle opened.
func (d *DB) Path() string { return d.path }

// Tx runs fn in one write transaction, begun as BEGIN IMMEDIATE, and
// commits when fn returns nil.
func (d *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	if d == nil || d.sqlDB == nil {
		return fmt.Errorf("%w: database handle is closed", ErrReadOnly)
	}
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return classifyErr(d.path, "cannot begin a write transaction", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		var de *sqlite.Error
		if errors.As(err, &de) {
			return classifyErr(d.path, "cannot write to the database", err)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return classifyErr(d.path, "cannot commit the write transaction", err)
	}
	return nil
}

// classifiedError carries a driver error for errors.As while its text
// stays a fixed message: SQLite puts names from the file in some driver
// messages, and none of that text reaches the user.
type classifiedError struct {
	msg      string
	sentinel error
	cause    error
}

func (e *classifiedError) Error() string { return e.msg }

func (e *classifiedError) Unwrap() []error {
	if e.sentinel == nil {
		return []error{e.cause}
	}
	return []error{e.sentinel, e.cause}
}

// classifyErr maps a driver or OS error to the error localdb reports for
// path and op. Only SQLITE_CORRUPT and SQLITE_NOTADB become ErrCorrupt,
// SQLITE_BUSY and SQLITE_LOCKED become ErrBusy, and context cancellation
// and deadline errors stay reachable with errors.Is. The driver's error
// stays reachable with errors.As in every case, but its text is never
// printed: the report uses a fixed text for each known code instead. A
// busy database, a full disk, a read error, no permission or a cancelled
// context must never tell the user to delete good data.
func classifyErr(path, op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("localdb: %s: %s: %w; run soho again", path, op, err)
	}
	var de *sqlite.Error
	if errors.As(err, &de) {
		var sentinel error
		cause, action := "the database operation failed", "run soho again"
		switch de.Code() & 0xff {
		case sqliteBusy, sqliteLocked:
			sentinel, cause = ErrBusy, "the database is locked by another process"
		case sqliteCorrupt, sqliteNotADB:
			sentinel, cause = ErrCorrupt, "the database file is damaged"
			action = "keep a copy of the file first, then move it away and run soho again"
		case sqliteFull:
			cause = "the disk is full"
		case sqliteIOErr:
			cause = "a read or write error occurred"
		case sqlitePerm:
			cause = "no permission to read or write the file"
		case sqliteCantOpen:
			cause = "cannot open the database file"
		case sqliteReadOnly:
			cause = "the file is read-only"
		case sqliteNoMem:
			cause = "out of memory"
		}
		msg := "localdb: "
		if sentinel != nil {
			msg = sentinel.Error() + ": "
		}
		msg += fmt.Sprintf("%s: %s: %s; %s", path, op, cause, action)
		return &classifiedError{msg: msg, sentinel: sentinel, cause: err}
	}
	return fmt.Errorf("localdb: %s: %s: %w; run soho again", path, op, err)
}

// dsnFor builds a SQLite file URI for path with the given query parameters.
// The path is escaped with the URI rules, so a folder holding ?, # or %
// opens the file named and not another one, and Windows drive and UNC
// paths keep their form.
func dsnFor(path string, params url.Values) string {
	slash := filepath.ToSlash(path)
	var u *url.URL
	switch {
	case len(slash) >= 3 && slash[1] == ':' && slash[2] == '/':
		// Windows drive: file:///C:/... (the drive is part of the path).
		u = &url.URL{Scheme: "file", Path: "/" + slash}
	default:
		// A UNC path gives file:////server/share/...: SQLite refuses a
		// URI whose authority is not empty or localhost.
		u = &url.URL{Scheme: "file", Path: slash}
	}
	u.RawQuery = params.Encode()
	return u.String()
}

func ensureStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("localdb: %s: cannot create the state folder: %w; check that the folder is writable and run soho again", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("localdb: %s: cannot inspect the state folder: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s: the state folder is a symbolic link; move it away and run soho again", ErrUnsafe, dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("localdb: %s: the state folder is not a directory; run soho again", dir)
	}
	if !ownedByCurrentUser(info) {
		return fmt.Errorf("%w: %s: the state folder belongs to another user; move it away and run soho again", ErrUnsafe, dir)
	}
	return nil
}

// checkExistingFile refuses a link or another user's file before SQLite
// opens it, and a non-empty file that is not an SQLite database. A zero-byte
// file is a new database.
func checkExistingFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("localdb: %s: cannot inspect the file: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s: it is a symbolic link; move it away and run soho again", ErrUnsafe, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s: it is not a regular file; move it away and run soho again", ErrForeign, path)
	}
	if !ownedByCurrentUser(info) {
		return fmt.Errorf("%w: %s: it belongs to another user; move it away and run soho again", ErrUnsafe, path)
	}
	if info.Size() == 0 {
		return nil
	}
	ok, headerErr := hasSQLiteHeader(path)
	if headerErr != nil {
		return classifyErr(path, "cannot read the file header", headerErr)
	}
	if !ok {
		return fmt.Errorf("%w: %s: it is not an SQLite database; move it away and run soho again", ErrForeign, path)
	}
	return nil
}

// hasSQLiteHeader reports whether the file starts with the SQLite header.
// An error means the header could not be read at all (no permission, a
// read error): that is not proof the file is not an SQLite database.
func hasSQLiteHeader(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	header := make([]byte, 16)
	n, readErr := f.Read(header)
	if readErr != nil {
		return false, readErr
	}
	return n == 16 && string(header) == "SQLite format 3\x00", nil
}

// precreateFile makes a missing file 0600 before SQLite writes to it. On
// Windows the mode bits do not exist, so no Chmod is made there.
func precreateFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("localdb: %s: cannot create the database file: %w; check that the folder is writable and run soho again", path, err)
	}
	if runtime.GOOS != "windows" {
		if err := f.Chmod(0o600); err != nil {
			_ = f.Close()
			return fmt.Errorf("localdb: %s: cannot set the database file to mode 0600: %w", path, err)
		}
	}
	return f.Close()
}

// narrowFile narrows an existing own file that other users can reach, after
// its identity is known to be claimable. Windows has no mode bits, so it
// changes nothing there.
func narrowFile(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("localdb: %s: cannot inspect the file: %w", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return fmt.Errorf("localdb: %s: cannot set the database file to mode 0600: %w", path, err)
		}
	}
	return nil
}

// probeIdentity reads the identity of an existing file through a read-only
// connection, so a foreign or newer file is refused before any write,
// including a checkpoint of a pending -wal, reaches it. Other processes may
// be creating the same file, so it waits up to about 2 seconds for a read
// that no write crossed.
func probeIdentity(ctx context.Context, path string) error {
	return stableRead(ctx, path, 100, 20*time.Millisecond, func(file string, immutable bool) error {
		db, err := openReadOnlyConn(ctx, path, file, immutable)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		return checkIdentity(ctx, db, path, false)
	})
}

func tightenSidecars(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := path + suffix
		info, err := os.Lstat(sidecar)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("localdb: %s: cannot inspect the file: %w", sidecar, err)
		}
		if info.Mode().Perm() != 0o600 {
			if err := os.Chmod(sidecar, 0o600); err != nil {
				return fmt.Errorf("localdb: %s: cannot set the file to mode 0600: %w", sidecar, err)
			}
		}
	}
	return nil
}

// identityQueryHook, when set, runs inside checkIdentity after the first
// query of the identity snapshot. It is a test seam only; nil in
// production.
var identityQueryHook func()

// checkIdentity reads application_id, user_version and the tables in one
// deferred read transaction of one connection, so all of them describe
// the same snapshot: when another process commits the first migration
// between the queries, a good file is not mistaken for a foreign one.
// For the probe (readOnly false) a file with no application_id and no
// tables is claimable: it is what a process leaves when it dies before
// the first migration. For Read the same file is ErrAbsent, and a file
// with tables but no application_id is foreign.
func checkIdentity(ctx context.Context, db *sql.DB, path string, readOnly bool) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return classifyErr(path, "cannot open a connection", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return classifyErr(path, "cannot begin the identity check", err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()
	var applicationID, version int64
	if err := conn.QueryRowContext(ctx, "PRAGMA application_id").Scan(&applicationID); err != nil {
		return classifyErr(path, "cannot read the database identity", err)
	}
	if identityQueryHook != nil {
		identityQueryHook()
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return classifyErr(path, "cannot read the database version", err)
	}
	var tableCount int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&tableCount); err != nil {
		return classifyErr(path, "cannot inspect the database tables", err)
	}
	if applicationID != 0 && applicationID != ApplicationID {
		return fmt.Errorf("%w: %s: it belongs to another program (application_id %d); move it away and run soho again", ErrForeign, path, applicationID)
	}
	if version > CurrentVersion {
		return fmt.Errorf("%w: %s: format version %d is newer than this soho supports (%d); upgrade soho and run it again", ErrNewer, path, version, CurrentVersion)
	}
	if applicationID == 0 {
		if tableCount > 0 {
			return fmt.Errorf("%w: %s: it has tables but no soho application_id; move it away and run soho again", ErrForeign, path)
		}
		if readOnly {
			return fmt.Errorf("%w: %s: it is not a migrated soho database", ErrAbsent, path)
		}
		return nil
	}
	// application_id is soho's: a current file must carry the meta table.
	if version >= 1 {
		var metaCount int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'").Scan(&metaCount); err != nil {
			return classifyErr(path, "cannot inspect the database tables", err)
		}
		if metaCount == 0 {
			return fmt.Errorf("%w: %s: the meta table is missing; keep a copy of the file first, then move it away and run soho again", ErrCorrupt, path)
		}
	}
	return nil
}

func pingAndMigrate(ctx context.Context, db *sql.DB, path, version string) error {
	if err := db.PingContext(ctx); err != nil {
		return classifyErr(path, "cannot open the database", err)
	}
	if err := checkIdentity(ctx, db, path, false); err != nil {
		return err
	}
	for _, m := range migrations {
		if err := applyMigration(ctx, db, path, version, m); err != nil {
			return err
		}
	}
	return nil
}

// migration is one step of the format history, applied in order.
type migration struct {
	version int64
	apply   func(ctx context.Context, tx *sql.Tx, path, version string) error
}

var migrations = []migration{
	{version: 1, apply: migrateV1},
	{version: 2, apply: migrateV2},
}

// applyMigration runs one migration in its own BEGIN IMMEDIATE transaction
// and reads the version again after the lock, so two processes racing a
// first open migrate once. The newer-version test comes first: a file a
// newer soho migrated between the probe and the lock gives ErrNewer, not a
// skip.
func applyMigration(ctx context.Context, db *sql.DB, path, version string, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return classifyErr(path, "cannot begin the migration", err)
	}
	var current int64
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		_ = tx.Rollback()
		return classifyErr(path, "cannot read the database version in the migration", err)
	}
	if current > CurrentVersion {
		_ = tx.Rollback()
		return fmt.Errorf("%w: %s: format version %d is newer than this soho supports (%d); upgrade soho and run it again", ErrNewer, path, current, CurrentVersion)
	}
	if current >= m.version {
		_ = tx.Rollback()
		return nil
	}
	if err := m.apply(ctx, tx, path, version); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA application_id = "+strconv.FormatInt(ApplicationID, 10)); err != nil {
		_ = tx.Rollback()
		return classifyErr(path, "cannot stamp the database identity in the migration", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.FormatInt(m.version, 10)); err != nil {
		_ = tx.Rollback()
		return classifyErr(path, "cannot stamp the database version in the migration", err)
	}
	if err := tx.Commit(); err != nil {
		return classifyErr(path, "cannot commit the migration", err)
	}
	return nil
}

func migrateV1(ctx context.Context, tx *sql.Tx, path, version string) error {
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"); err != nil {
		return classifyErr(path, "cannot create the meta table", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO meta (key, value) VALUES ('version', ?)", version); err != nil {
		return classifyErr(path, "cannot record the creating version", err)
	}
	return nil
}

// migrateV2 creates the numbered task store: tasks and the needs they
// depend on. Needs are given only when a task is created, so no cycle
// can form; the primary key of task_needs keeps one row per pair.
func migrateV2(ctx context.Context, tx *sql.Tx, path, version string) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS tasks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			project TEXT NOT NULL,
			title TEXT NOT NULL,
			key TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL CHECK (state IN ('todo', 'working', 'done')),
			outcome TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'finished', 'failed', 'canceled')),
			created_by TEXT NOT NULL DEFAULT '',
			created_ns INTEGER NOT NULL DEFAULT 0,
			updated_ns INTEGER NOT NULL DEFAULT 0,
			claim INTEGER NOT NULL DEFAULT 0,
			holder_state TEXT NOT NULL DEFAULT '',
			holder_agent TEXT NOT NULL DEFAULT '',
			taken_ns INTEGER NOT NULL DEFAULT 0,
			lease_until_ns INTEGER NOT NULL DEFAULT 0,
			CHECK ((outcome <> '') = (state = 'done'))
		)`,
		`CREATE TABLE IF NOT EXISTS task_needs (
			task INTEGER NOT NULL REFERENCES tasks(id),
			needs INTEGER NOT NULL REFERENCES tasks(id),
			PRIMARY KEY (task, needs),
			CHECK (task <> needs)
		)`,
		"CREATE INDEX IF NOT EXISTS tasks_holder_idx ON tasks (holder_state, holder_agent, taken_ns)",
		"CREATE INDEX IF NOT EXISTS tasks_project_idx ON tasks (project, id)",
		"CREATE INDEX IF NOT EXISTS tasks_project_key_idx ON tasks (project, key)",
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return classifyErr(path, "cannot create the tasks tables", err)
		}
	}
	return nil
}
