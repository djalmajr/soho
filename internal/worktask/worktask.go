// Package worktask is the only bridge between the commands and the
// numbered task store of internal/tasks. Every function returns
// nothing and never fails its caller: a database that is locked,
// foreign, damaged or unwritable leaves every command answering as
// before, with at most one friction line for the refusal. Each call
// opens and closes its own store on a two-second context, and
// Heartbeat and End never create the database file.
package worktask

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
)

// Lease is how long a worker task stays held by its holder.
const Lease = 2 * time.Hour

// callTimeout bounds one call to the database, so a locked database
// delays a command by at most this much.
const callTimeout = 2 * time.Second

// heartbeatThreshold is how much lease left a heartbeat writes for:
// a heartbeat with more than this left changes nothing.
const heartbeatThreshold = 90 * time.Minute

// refusalSilence is the one-minute quiet after a database refusal,
// per database path, for the life of the process: a locked database
// costs two seconds for each call, and accept makes two calls, so
// after the first refusal the next calls for that path do nothing
// and write no line. Another path in the same process still writes.
var refusalSilence struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func silenced(path string) bool {
	if path == "" {
		return false
	}
	refusalSilence.mu.Lock()
	defer refusalSilence.mu.Unlock()
	if refusalSilence.until == nil {
		return false
	}
	return time.Now().Before(refusalSilence.until[path])
}

func quiet(env platform.Env) bool {
	path, err := localdb.Path(env)
	if err != nil {
		return false
	}
	return silenced(path)
}

// refused logs the refusal once for the command and silences this
// database path for a minute, except for invalid arguments, which
// are not a refusal of the database.
func refused(env platform.Env, friction *Friction, err error) {
	friction.note(err)
	if errors.Is(err, tasks.ErrInvalid) {
		return
	}
	if path, perr := localdb.Path(env); perr == nil {
		refusalSilence.mu.Lock()
		if refusalSilence.until == nil {
			refusalSilence.until = map[string]time.Time{}
		}
		refusalSilence.until[path] = time.Now().Add(time.Minute)
		refusalSilence.mu.Unlock()
	}
}

// Friction writes one line in the session friction log the first time
// a call is refused, and stays silent afterwards. One Friction is
// one command.
type Friction struct {
	path    string
	command string
	mu      sync.Mutex
	logged  bool
}

// NewFriction makes the friction sink of one command, writing to
// path (the session's friction.log) under command.
func NewFriction(path, command string) *Friction {
	return &Friction{path: path, command: command}
}

func (f *Friction) note(err error) {
	if f == nil || err == nil {
		return
	}
	f.mu.Lock()
	if f.logged {
		f.mu.Unlock()
		return
	}
	f.logged = true
	f.mu.Unlock()
	if f.path == "" {
		return
	}
	file, openErr := os.OpenFile(f.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if openErr != nil {
		return
	}
	defer func() { _ = file.Close() }()
	_, _ = fmt.Fprintf(file, "%s\terror\t%s\tworktask: %s\n", time.Now().UTC().Format("2006-01-02T15:04:05Z"), f.command, err.Error())
}

// KeyFor names the work of a dispatch: an edit role with a well
// formed Slice: line shares one key by slice, every other dispatch
// by the brief digest and the agent, so two reviewers of one brief
// keep one task each.
func KeyFor(edit bool, sliceKey string, wellFormed bool, briefSHA, agent string) string {
	if edit && wellFormed && sliceKey != "" {
		return "slice:" + sliceKey
	}
	return "brief:" + briefSHA + ":" + agent
}

// Begin begins the task of a dispatch for req.Holder. It creates the
// database when absent, recording version in meta.version as
// localdb.Open documents; under SOHO_NOWRITE=1 it does nothing.
func Begin(env platform.Env, req tasks.BeginRequest, version string, friction *Friction) {
	defer func() { _ = recover() }()
	if env.Get("SOHO_NOWRITE") == "1" || quiet(env) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	store, err := tasks.Open(ctx, env, version)
	if err != nil {
		refused(env, friction, err)
		return
	}
	defer func() { _ = store.Close() }()
	if _, err := store.Begin(ctx, req, Lease); err != nil {
		refused(env, friction, err)
	}
}

// Heartbeat renews the tasks holder holds, but only when the
// earliest lease among them is less than heartbeatThreshold away,
// which it learns with tasks.HeldUntil first: Current hides a task
// whose lease is over, and a heartbeat after the night must still
// take it again. With no database file it does nothing and
// creates nothing.
func Heartbeat(env platform.Env, holder tasks.Holder, friction *Friction) {
	defer func() { _ = recover() }()
	if env.Get("SOHO_NOWRITE") == "1" || quiet(env) {
		return
	}
	if !databaseExists(env) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	until, found, err := tasks.HeldUntil(ctx, env, holder)
	if err != nil {
		refused(env, friction, err)
		return
	}
	if !found || time.Until(until) > heartbeatThreshold {
		return
	}
	store, err := tasks.Open(ctx, env, "dev")
	if err != nil {
		refused(env, friction, err)
		return
	}
	defer func() { _ = store.Close() }()
	if err := store.Heartbeat(ctx, holder, Lease); err != nil {
		refused(env, friction, err)
	}
}

// CurrentNumber renews holder's tasks with Heartbeat, because the
// caller is alive, then returns the number of the task holder took
// last, or 0 when there is none. It keeps the package rules: one
// two-second budget for both steps, silence after a refusal, nothing
// on stdout or stderr, never creates the database, and no write
// under SOHO_NOWRITE=1 (the read still works).
func CurrentNumber(env platform.Env, holder tasks.Holder) int64 {
	defer func() { _ = recover() }()
	if holder.State == "" || holder.Agent == "" {
		return 0
	}
	start := time.Now()
	Heartbeat(env, holder, nil)
	remaining := callTimeout - time.Since(start)
	if remaining <= 0 {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	defer cancel()
	current, found, err := tasks.Current(ctx, env, holder)
	if err != nil || !found {
		return 0
	}
	return current.ID
}

// End ends every task holder holds, finished when complete and back
// to todo otherwise. With no database file it does nothing and
// creates nothing.
func End(env platform.Env, holder tasks.Holder, complete bool, friction *Friction) {
	defer func() { _ = recover() }()
	if env.Get("SOHO_NOWRITE") == "1" || quiet(env) {
		return
	}
	if !databaseExists(env) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	store, err := tasks.Open(ctx, env, "dev")
	if err != nil {
		refused(env, friction, err)
		return
	}
	defer func() { _ = store.Close() }()
	if err := store.End(ctx, holder, complete); err != nil {
		refused(env, friction, err)
	}
}

func databaseExists(env platform.Env) bool {
	path, err := localdb.Path(env)
	if err != nil {
		return false
	}
	_, err = os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist) && err == nil
}

// FrictionPath is the friction log of the session at sd.
func FrictionPath(sd string) string {
	return filepath.Join(sd, "friction.log")
}
