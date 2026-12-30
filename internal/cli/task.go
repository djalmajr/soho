package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/worktask"
)

// cmdTask runs `soho task`: the numbered tasks of the local database.
// Reads (`list`, `show`) make no herdr or hc call. Writes name a
// worker from the environment alone; a non-worker is resolved as
// `dispatch` resolves its session (taskCaller).
func cmdTask(args []string, env platform.Env, cwd string) int {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = platform.Stdout.Write([]byte(commandHelp("task")))
		return 0
	}
	if env.Get("SOHO_NOWRITE") == "1" && (len(args) == 0 || (args[0] != "list" && args[0] != "show")) {
		dieNowriteGenericRefusal("task", append([]string{"task"}, args...))
	}
	if len(args) == 0 {
		return taskUsageError("a subcommand is required")
	}
	ctx := context.Background()
	switch args[0] {
	case "create":
		return cmdTaskCreate(args[1:], env, cwd, ctx)
	case "list":
		return cmdTaskList(args[1:], env, cwd, ctx)
	case "show":
		return cmdTaskShow(args[1:], env, cwd, ctx)
	case "take":
		return cmdTaskTake(args[1:], env, cwd, ctx)
	case "finish":
		return cmdTaskFinish(args[1:], env, cwd, ctx)
	case "give-back":
		return cmdTaskGiveBack(args[1:], env, cwd, ctx)
	case "cancel":
		return cmdTaskCancel(args[1:], env, cwd, ctx)
	default:
		return taskUsageError(fmt.Sprintf("unknown subcommand %q", args[0]))
	}
}

func taskUsageError(message string) int {
	_, _ = fmt.Fprintf(platform.Stderr, "soho task: %s\n", message)
	_, _ = fmt.Fprintf(platform.Stderr, "soho task: %s\n", taskUsageText)
	return 2
}

const taskUsageText = "usage: soho task create \"<title>\" [--project <dir>] [--needs <n>]... | list [--project <dir>] [--all] [--done] [--json] | show <n> [--json] | take <n> | finish <n> [--failed] | give-back <n> | cancel <n>"

// taskOptions is one parsed task invocation.
type taskOptions struct {
	project    string
	projectSet bool
	needs      []int64
	all        bool
	done       bool
	json       bool
	failed     bool
}

// parseTaskArgs parses what follows a task subcommand. Every option
// may come before or after the arguments. allowed names the valued
// and bare flags this subcommand takes.
func parseTaskArgs(args []string, valued, bare map[string]bool) (taskOptions, []string, string) {
	var opts taskOptions
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			// What follows is text, also a title that starts with a dash.
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		name, value, hasEq := strings.Cut(arg, "=")
		if valued[name] {
			if !hasEq {
				if i+1 >= len(args) || args[i+1] == "" {
					return opts, nil, fmt.Sprintf("%s needs a value", name)
				}
				value = args[i+1]
				i++
			}
			switch name {
			case "--project":
				opts.project, opts.projectSet = value, true
			case "--needs":
				need, ok := parseTaskNumber(value)
				if !ok {
					return opts, nil, fmt.Sprintf("--needs: %q is not a positive task number", value)
				}
				opts.needs = append(opts.needs, need)
			}
			continue
		}
		if bare[name] {
			if hasEq {
				return opts, nil, fmt.Sprintf("%s takes no value", name)
			}
			switch name {
			case "--all":
				opts.all = true
			case "--done":
				opts.done = true
			case "--json":
				opts.json = true
			case "--failed":
				opts.failed = true
			}
			continue
		}
		return opts, nil, fmt.Sprintf("unknown flag %q", arg)
	}
	return opts, positional, ""
}

func parseTaskNumber(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func taskNumberArg(subcommand string, positional []string) (int64, int) {
	if len(positional) != 1 {
		return 0, taskUsageError(fmt.Sprintf("usage: soho task %s <n>", subcommand))
	}
	n, ok := parseTaskNumber(positional[0])
	if !ok {
		return 0, taskUsageError(fmt.Sprintf("task %s: %q is not a positive task number", subcommand, positional[0]))
	}
	return n, 0
}

// taskCaller names the caller as a holder and its session id, or
// fails with the one message a write command prints. A worker is
// named from the environment alone (workerHolder). A caller with a
// registry hint that is not in that roster is a released worker or
// a stale pane, never the orchestrator. Every other caller is the
// orchestrator, resolved the way `dispatch` resolves its session:
// the session id from core.WorkspaceIDOrError and the state folder
// from core.StateRootPath, with the folder required to exist already
// and nothing created; on native Core a child terminal of a
// registered orchestrator takes the parent's session, as dispatch
// does. The holder name is @orchestrator, which no worker can have,
// and the session id is the created_by dispatch writes.
func taskCaller(env platform.Env, cwd string) (holder tasks.Holder, sessionID string, fail string) {
	defer func() {
		if recover() != nil {
			holder, sessionID, fail = tasks.Holder{}, "", "could not resolve the session: run `soho init` first"
		}
	}()
	if holder, ok := workerHolder(env); ok {
		return holder, filepath.Base(holder.State), ""
	}
	if sd := registryDestination(env); sd != "" {
		return tasks.Holder{}, "", fmt.Sprintf("the roster of that session (%s) does not have this caller: run `soho init` first", sd)
	}
	if sd := env.Get("SOHO_REGISTRY_DIR"); sd != "" {
		return tasks.Holder{}, "", fmt.Sprintf("the session folder of this worker (%s) is gone: run `soho init` in a new session", sd)
	}
	cfg := core.LoadConfigFor(env, cwd, core.UserSelection{})
	var ownFail string
	id, err := core.WorkspaceIDOrError(env)
	if err == nil && !sessionmeta.ValidSessionID(id) {
		err = fmt.Errorf("%q is not the id of a session", id)
	}
	if err == nil {
		if sd := filepath.Join(core.StateRootPath(&cfg, env, cwd), id); isTaskDir(sd) {
			return tasks.Holder{State: sd, Agent: tasks.Orchestrator}, id, ""
		} else {
			ownFail = fmt.Sprintf("the session state folder %s does not exist: run `soho init` first", sd)
		}
	} else {
		ownFail = fmt.Sprintf("could not resolve the session (%v): run `soho init` first", err)
	}
	if holder, id, ok := adoptTaskParentSession(env, cwd, &cfg); ok {
		return holder, id, ""
	}
	return tasks.Holder{}, "", ownFail
}

// adoptTaskParentSession is the task counterpart of
// adoptDispatchParentSession: a Core child terminal with no session
// of its own takes the session of its live parent when that parent
// is the registered orchestrator of an existing session, proved
// through Core records and the sessionmeta record, never by name or
// cwd alone. Any failure returns false and the caller answers with
// its own-resolution message.
func adoptTaskParentSession(env platform.Env, cwd string, cfg *core.Config) (tasks.Holder, string, bool) {
	child := env.Get("HC_TERMINAL_ID")
	if child == "" || env.Get("SOHO_AGENT") != "" || !sessionmeta.ValidSessionID("hc-"+child) {
		return tasks.Holder{}, "", false
	}
	if core.TransportMode(cfg, env) != "hc" {
		return tasks.Holder{}, "", false
	}
	root := core.StateRootPath(cfg, env, cwd)
	parent, err := hcbackend.Parent(env)
	if err != nil || parent == "" || parent == child || !sessionmeta.ValidSessionID("hc-"+parent) {
		return tasks.Holder{}, "", false
	}
	_, parentSession, ok := liveParentSession(env, root, parent)
	if !ok {
		return tasks.Holder{}, "", false
	}
	if sd := filepath.Join(root, parentSession); isTaskDir(sd) {
		return tasks.Holder{State: sd, Agent: tasks.Orchestrator}, parentSession, true
	}
	return tasks.Holder{}, "", false
}

func isTaskDir(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// taskNoCaller prints the one session-failure message and returns 3.
func taskNoCaller(subcommand, fail string) int {
	_, _ = fmt.Fprintf(platform.Stderr, "soho task %s: %s\n", subcommand, queue.SanitizeForLine(fail))
	return 3
}

// resolveTaskProject returns the project root for --project, or the
// project of cwd when --project is absent.
func resolveTaskProject(env platform.Env, cwd, project string, set bool) (string, int) {
	if !set {
		if root := platform.StateProjectRoot(env, cwd); root != "" {
			return root, 0
		}
		return "", taskUsageError("--project: cannot resolve the project of the current folder")
	}
	if project == "" {
		return "", taskUsageError("--project needs a folder that exists")
	}
	abs := project
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(cwd, abs)
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", taskUsageError(fmt.Sprintf("--project %q does not exist", project))
	}
	// A link to a folder inside a repository gives the repository: Git answers
	// with paths from the real folder. Outside Git the folder keeps the name
	// it was given, which is the one its own session uses.
	if real, err := filepath.EvalSymlinks(abs); err == nil && real != abs {
		root := platform.StateProjectRoot(env, real)
		if _, err := os.Stat(filepath.Join(root, ".git")); root != "" && err == nil {
			return root, 0
		}
	}
	if root := platform.StateProjectRoot(env, abs); root != "" {
		return root, 0
	}
	return "", taskUsageError(fmt.Sprintf("--project %q is not in a project", project))
}

// taskStoreError prints err and returns its task exit code: 2 for an
// invalid argument, 3 for a task that does not exist, 17 for a held,
// waiting, done or lost claim, and 4 for a database failure, with the
// store's message.
func taskStoreError(err error) int {
	switch {
	case errors.Is(err, tasks.ErrInvalid):
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: %s\n", queue.SanitizeForLine(err.Error()))
		return 2
	case errors.Is(err, tasks.ErrUnknown):
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: %s\n", queue.SanitizeForLine(err.Error()))
		return 3
	case errors.Is(err, tasks.ErrClosed), errors.Is(err, tasks.ErrHeld), errors.Is(err, tasks.ErrWaiting), errors.Is(err, tasks.ErrLost):
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: %s\n", queue.SanitizeForLine(err.Error()))
		return 17
	default:
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: %s\n", queue.SanitizeForLine(err.Error()))
		return 4
	}
}

func openTaskStore(ctx context.Context, env platform.Env) (*tasks.Store, int) {
	store, err := tasks.Open(ctx, env, version)
	if err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: %v\n", err)
		return nil, 4
	}
	return store, 0
}

// taskQueueInfo is the queue reading behind the computed states:
// which task numbers wait in the line, and which a holder runs,
// with the test mark.
type taskQueueInfo struct {
	waiting map[int64]bool
	testing map[int64]bool
}

func emptyTaskQueueInfo() taskQueueInfo {
	return taskQueueInfo{waiting: map[int64]bool{}, testing: map[int64]bool{}}
}

// readTaskQueue reads the heavy queue read-only. An absent or
// unreadable queue folder gives an empty reading, so held tasks
// read as working: the queue never blocks a task read.
func readTaskQueue(env platform.Env) taskQueueInfo {
	info := emptyTaskQueueInfo()
	cfg, problem, _ := queueRunConfig(env)
	if problem != "" {
		return info
	}
	// No slot limit: the held slots are read whatever their number.
	snap, err := queue.ReadOnly(queue.Options{Dir: cfg.Dir, Env: env})
	if err != nil {
		return info
	}
	for _, ticket := range snap.Waiting {
		if ticket.Task > 0 {
			info.waiting[ticket.Task] = true
		}
	}
	for _, holder := range snap.Holders {
		if holder.Held && holder.Ticket.Task > 0 && holder.Ticket.Test {
			info.testing[holder.Ticket.Task] = true
		}
	}
	return info
}

// displayState computes the state a person sees at the read: done,
// then, for a held task, testing, in-queue or working by the queue
// reading, then waiting, then todo.
func displayState(task tasks.Task, queueInfo taskQueueInfo) string {
	switch {
	case task.State == tasks.StateDone:
		return "done"
	case task.State == tasks.StateWorking && queueInfo.testing[task.ID]:
		return "testing"
	case task.State == tasks.StateWorking && queueInfo.waiting[task.ID]:
		return "in-queue"
	case task.State == tasks.StateWorking:
		return "working"
	case len(task.WaitsFor) > 0:
		return "waiting"
	default:
		return "todo"
	}
}

type taskHolderJSON struct {
	Session string `json:"session"`
	Agent   string `json:"agent"`
}

type taskJSON struct {
	Task       int64           `json:"task"`
	Project    string          `json:"project"`
	Title      string          `json:"title"`
	State      string          `json:"state"`
	Outcome    string          `json:"outcome,omitempty"`
	Needs      []int64         `json:"needs"`
	WaitsFor   []int64         `json:"waits_for"`
	Holder     *taskHolderJSON `json:"holder,omitempty"`
	Claim      int64           `json:"claim,omitempty"`
	LeaseUntil string          `json:"lease_until,omitempty"`
	CreatedBy  string          `json:"created_by"`
	Created    string          `json:"created"`
	Updated    string          `json:"updated"`
}

func taskToJSON(task tasks.Task, queueInfo taskQueueInfo) taskJSON {
	out := taskJSON{
		Task:      task.ID,
		Project:   task.Project,
		Title:     task.Title,
		State:     displayState(task, queueInfo),
		Outcome:   string(task.Outcome),
		Needs:     append([]int64{}, task.Needs...),
		WaitsFor:  append([]int64{}, task.WaitsFor...),
		CreatedBy: task.CreatedBy,
		Created:   time.Unix(0, task.CreatedNs).UTC().Format(time.RFC3339),
		Updated:   time.Unix(0, task.UpdatedNs).UTC().Format(time.RFC3339),
	}
	if task.State == tasks.StateWorking && task.Holder.Agent != "" {
		out.Holder = &taskHolderJSON{Session: task.Holder.State, Agent: task.Holder.Agent}
		out.Claim = task.Claim
		if task.LeaseUntilNs > 0 {
			out.LeaseUntil = time.Unix(0, task.LeaseUntilNs).UTC().Format(time.RFC3339)
		}
	}
	return out
}

func writeTaskJSON(task tasks.Task, queueInfo taskQueueInfo) int {
	data, err := json.Marshal(taskToJSON(task, queueInfo))
	if err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: %v\n", err)
		return 4
	}
	_, _ = platform.Stdout.Write(append(data, '\n'))
	return 0
}

func getTaskForOutput(ctx context.Context, env platform.Env, id int64) (tasks.Task, int) {
	task, err := tasks.Get(ctx, env, id)
	if err != nil {
		return tasks.Task{}, taskStoreError(err)
	}
	return task, 0
}

func printTaskAfterWrite(ctx context.Context, env platform.Env, id int64) int {
	task, code := getTaskForOutput(ctx, env, id)
	if code != 0 {
		return code
	}
	return writeTaskJSON(task, readTaskQueue(env))
}

func cmdTaskCreate(args []string, env platform.Env, cwd string, ctx context.Context) int {
	opts, positional, problem := parseTaskArgs(args, map[string]bool{"--project": true, "--needs": true}, nil)
	if problem != "" {
		return taskUsageError(problem)
	}
	if len(positional) != 1 {
		return taskUsageError(`usage: soho task create "<title>" [--project <dir>] [--needs <n>]...`)
	}
	_, sessionID, fail := taskCaller(env, cwd)
	if fail != "" {
		return taskNoCaller("create", fail)
	}
	root, code := resolveTaskProject(env, cwd, opts.project, opts.projectSet)
	if code != 0 {
		return code
	}
	store, code := openTaskStore(ctx, env)
	if store == nil {
		return code
	}
	id, err := store.Create(ctx, tasks.New{Project: root, Title: positional[0], CreatedBy: sessionID, Needs: opts.needs})
	_ = store.Close()
	if err != nil {
		return taskStoreError(err)
	}
	return printTaskAfterWrite(ctx, env, id)
}

func cmdTaskList(args []string, env platform.Env, cwd string, ctx context.Context) int {
	opts, positional, problem := parseTaskArgs(args, map[string]bool{"--project": true}, map[string]bool{"--all": true, "--done": true, "--json": true})
	if problem != "" {
		return taskUsageError(problem)
	}
	if len(positional) != 0 {
		return taskUsageError("usage: soho task list [--project <dir>] [--all] [--done] [--json]")
	}
	if opts.all && opts.projectSet {
		return taskUsageError("--project does not go with --all")
	}
	project := ""
	if !opts.all {
		root, code := resolveTaskProject(env, cwd, opts.project, opts.projectSet)
		if code != 0 {
			return code
		}
		project = root
	}
	list, err := tasks.List(ctx, env, project)
	if err != nil {
		return taskStoreError(err)
	}
	shown := list[:0]
	for _, task := range list {
		if !opts.done && task.State == tasks.StateDone {
			continue
		}
		shown = append(shown, task)
	}
	queueInfo := readTaskQueue(env)
	if opts.json {
		docs := make([]taskJSON, 0, len(shown))
		for _, task := range shown {
			docs = append(docs, taskToJSON(task, queueInfo))
		}
		data, err := json.Marshal(struct {
			Schema int        `json:"schema"`
			Tasks  []taskJSON `json:"tasks"`
		}{Schema: 1, Tasks: docs})
		if err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "soho task: %v\n", err)
			return 4
		}
		_, _ = platform.Stdout.Write(append(data, '\n'))
		return 0
	}
	if len(shown) == 0 {
		_, _ = fmt.Fprintln(platform.Stdout, "no tasks")
		return 0
	}
	w := tabwriter.NewWriter(platform.Stdout, 0, 0, 2, ' ', 0)
	if opts.all {
		_, _ = fmt.Fprintln(w, "TASK\tSTATE\tPROJECT\tHOLDER\tNEEDS\tTITLE")
		for _, task := range shown {
			_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", task.ID, displayState(task, queueInfo), queue.SanitizeForLine(task.Project), taskHolderCell(task), taskNeedsCell(task.Needs), queue.SanitizeForLine(task.Title))
		}
	} else {
		_, _ = fmt.Fprintln(w, "TASK\tSTATE\tHOLDER\tNEEDS\tTITLE")
		for _, task := range shown {
			_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", task.ID, displayState(task, queueInfo), taskHolderCell(task), taskNeedsCell(task.Needs), queue.SanitizeForLine(task.Title))
		}
	}
	if err := w.Flush(); err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: %v\n", err)
		return 4
	}
	return 0
}

func taskHolderCell(task tasks.Task) string {
	if task.State == tasks.StateWorking && task.Holder.Agent != "" {
		return queue.SanitizeForLine(task.Holder.Agent)
	}
	return "-"
}

func taskNeedsCell(needs []int64) string {
	if len(needs) == 0 {
		return "-"
	}
	parts := make([]string, len(needs))
	for i, need := range needs {
		parts[i] = strconv.FormatInt(need, 10)
	}
	return strings.Join(parts, ", ")
}

func cmdTaskShow(args []string, env platform.Env, cwd string, ctx context.Context) int {
	opts, positional, problem := parseTaskArgs(args, nil, map[string]bool{"--json": true})
	if problem != "" {
		return taskUsageError(problem)
	}
	id, code := taskNumberArg("show", positional)
	if code != 0 {
		return code
	}
	task, code := getTaskForOutput(ctx, env, id)
	if code != 0 {
		return code
	}
	if opts.json {
		return writeTaskJSON(task, readTaskQueue(env))
	}
	return writeTaskText(task, readTaskQueue(env))
}

func writeTaskText(task tasks.Task, queueInfo taskQueueInfo) int {
	_, _ = fmt.Fprintf(platform.Stdout, "task: %d\n", task.ID)
	_, _ = fmt.Fprintf(platform.Stdout, "state: %s\n", displayState(task, queueInfo))
	_, _ = fmt.Fprintf(platform.Stdout, "project: %s\n", queue.SanitizeForLine(task.Project))
	_, _ = fmt.Fprintf(platform.Stdout, "title: %s\n", queue.SanitizeForLine(task.Title))
	if task.State == tasks.StateWorking && task.Holder.Agent != "" {
		_, _ = fmt.Fprintf(platform.Stdout, "holder: %s\n", queue.SanitizeForLine(task.Holder.Agent))
		if task.LeaseUntilNs > 0 {
			_, _ = fmt.Fprintf(platform.Stdout, "lease_until: %s\n", time.Unix(0, task.LeaseUntilNs).UTC().Format(time.RFC3339))
		}
	}
	if task.State == tasks.StateDone && task.Outcome != "" {
		_, _ = fmt.Fprintf(platform.Stdout, "outcome: %s\n", task.Outcome)
	}
	_, _ = fmt.Fprintf(platform.Stdout, "needs: %s\n", taskNeedsCell(task.Needs))
	_, _ = fmt.Fprintf(platform.Stdout, "waits_for: %s\n", taskNeedsCell(task.WaitsFor))
	_, _ = fmt.Fprintf(platform.Stdout, "created_by: %s\n", queue.SanitizeForLine(task.CreatedBy))
	_, _ = fmt.Fprintf(platform.Stdout, "created: %s\n", time.Unix(0, task.CreatedNs).UTC().Format(time.RFC3339))
	_, _ = fmt.Fprintf(platform.Stdout, "updated: %s\n", time.Unix(0, task.UpdatedNs).UTC().Format(time.RFC3339))
	return 0
}

// taskHeldByCaller returns the task when the caller holds it with a
// live lease, and a 17 code with its message otherwise.
func taskHeldByCaller(ctx context.Context, env platform.Env, holder tasks.Holder, id int64) (tasks.Task, int) {
	task, code := getTaskForOutput(ctx, env, id)
	if code != 0 {
		return tasks.Task{}, code
	}
	if task.State == tasks.StateDone {
		_, _ = fmt.Fprintf(platform.Stderr, "soho task: task %d is done: create a new task instead\n", id)
		return tasks.Task{}, 17
	}
	if task.State != tasks.StateWorking || task.Holder != holder || time.Now().UnixNano() >= task.LeaseUntilNs {
		if task.State == tasks.StateWorking && task.Holder.Agent != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "soho task: task %d is held by %s: wait for its lease to end\n", id, queue.SanitizeForLine(task.Holder.Agent))
		} else if len(task.WaitsFor) > 0 {
			_, _ = fmt.Fprintf(platform.Stderr, "soho task: task %d waits for its needs (%s): take it after they finish\n", id, taskNeedsCell(task.WaitsFor))
		} else {
			_, _ = fmt.Fprintf(platform.Stderr, "soho task: task %d is not held by you: take it first\n", id)
		}
		return tasks.Task{}, 17
	}
	return task, 0
}

func cmdTaskTake(args []string, env platform.Env, cwd string, ctx context.Context) int {
	_, positional, problem := parseTaskArgs(args, nil, nil)
	if problem != "" {
		return taskUsageError(problem)
	}
	id, code := taskNumberArg("take", positional)
	if code != 0 {
		return code
	}
	holder, _, fail := taskCaller(env, cwd)
	if fail != "" {
		return taskNoCaller("take", fail)
	}
	// The caller that already holds the task renews it: same claim,
	// later end. Everything else goes through Take.
	if current, code := getTaskForOutput(ctx, env, id); code == 0 && current.State == tasks.StateWorking && current.Holder == holder && time.Now().UnixNano() < current.LeaseUntilNs {
		store, code := openTaskStore(ctx, env)
		if store == nil {
			return code
		}
		err := store.Renew(ctx, tasks.Claim{Task: id, Number: current.Claim}, worktask.Lease)
		_ = store.Close()
		if err != nil {
			return taskStoreError(err)
		}
		return printTaskAfterWrite(ctx, env, id)
	} else if code != 0 {
		// A read failure here (no such task, database) is the
		// answer; Take would repeat it.
		return code
	}
	store, code := openTaskStore(ctx, env)
	if store == nil {
		return code
	}
	_, err := store.Take(ctx, id, holder, worktask.Lease)
	_ = store.Close()
	if err != nil {
		if errors.Is(err, tasks.ErrWaiting) {
			if current, getCode := getTaskForOutput(ctx, env, id); getCode == 0 && len(current.WaitsFor) > 0 {
				_, _ = fmt.Fprintf(platform.Stderr, "soho task take: task %d waits for its needs (%s): wait for them to finish\n", id, taskNeedsCell(current.WaitsFor))
				return 17
			}
		}
		return taskStoreError(err)
	}
	return printTaskAfterWrite(ctx, env, id)
}

func cmdTaskFinish(args []string, env platform.Env, cwd string, ctx context.Context) int {
	opts, positional, problem := parseTaskArgs(args, nil, map[string]bool{"--failed": true})
	if problem != "" {
		return taskUsageError(problem)
	}
	id, code := taskNumberArg("finish", positional)
	if code != 0 {
		return code
	}
	holder, _, fail := taskCaller(env, cwd)
	if fail != "" {
		return taskNoCaller("finish", fail)
	}
	current, code := taskHeldByCaller(ctx, env, holder, id)
	if code != 0 {
		return code
	}
	outcome := tasks.Finished
	if opts.failed {
		outcome = tasks.Failed
	}
	store, code := openTaskStore(ctx, env)
	if store == nil {
		return code
	}
	err := store.Finish(ctx, tasks.Claim{Task: id, Number: current.Claim}, outcome)
	_ = store.Close()
	if err != nil {
		return taskStoreError(err)
	}
	return printTaskAfterWrite(ctx, env, id)
}

func cmdTaskGiveBack(args []string, env platform.Env, cwd string, ctx context.Context) int {
	_, positional, problem := parseTaskArgs(args, nil, nil)
	if problem != "" {
		return taskUsageError(problem)
	}
	id, code := taskNumberArg("give-back", positional)
	if code != 0 {
		return code
	}
	holder, _, fail := taskCaller(env, cwd)
	if fail != "" {
		return taskNoCaller("give-back", fail)
	}
	current, code := taskHeldByCaller(ctx, env, holder, id)
	if code != 0 {
		return code
	}
	store, code := openTaskStore(ctx, env)
	if store == nil {
		return code
	}
	err := store.GiveBack(ctx, tasks.Claim{Task: id, Number: current.Claim})
	_ = store.Close()
	if err != nil {
		return taskStoreError(err)
	}
	return printTaskAfterWrite(ctx, env, id)
}

func cmdTaskCancel(args []string, env platform.Env, cwd string, ctx context.Context) int {
	_, positional, problem := parseTaskArgs(args, nil, nil)
	if problem != "" {
		return taskUsageError(problem)
	}
	id, code := taskNumberArg("cancel", positional)
	if code != 0 {
		return code
	}
	if _, _, fail := taskCaller(env, cwd); fail != "" {
		return taskNoCaller("cancel", fail)
	}
	// The read comes first: a number that does not exist creates no database.
	if _, code := getTaskForOutput(ctx, env, id); code != 0 {
		return code
	}
	store, code := openTaskStore(ctx, env)
	if store == nil {
		return code
	}
	err := store.Cancel(ctx, id)
	_ = store.Close()
	if err != nil {
		return taskStoreError(err)
	}
	return printTaskAfterWrite(ctx, env, id)
}
