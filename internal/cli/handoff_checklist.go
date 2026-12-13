package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// handoffChecklist is one source of the open checklist items the summary
// carries (SOH-723): the orchestrator's own task list and each worker's
// notes file. Items always marshal (possibly empty); Unavailable is omitted
// when the source was read.
type handoffChecklist struct {
	Agent       string                 `json:"agent"`
	Source      string                 `json:"source"`
	Items       []handoffChecklistItem `json:"items"`
	Unavailable string                 `json:"unavailable,omitempty"`
}

type handoffChecklistItem struct {
	Status string `json:"status"`
	Text   string `json:"text"`
}

const (
	handoffChecklistMaxItems     = 200
	handoffChecklistMaxTaskFiles = 2000
	handoffChecklistMaxBytes     = 1 << 20
	handoffChecklistNone         = "the orchestrator's harness keeps no readable checklist"
)

// handoffChecklists assembles the summary's checklist sources: the
// orchestrator first, then the workers in roster order. It never fails: a
// checklist problem shows only in Unavailable (decision 4).
func handoffChecklists(stateDir string, roster []core.RosterRow, orchestratorName string, env platform.Env) []handoffChecklist {
	out := []handoffChecklist{handoffOrchestratorChecklist(orchestratorName, env)}
	for _, row := range roster {
		if len(row.Fields) == 0 || row.Fields[0] == "" {
			continue
		}
		if entry, ok := handoffWorkerChecklist(stateDir, row.Fields[0]); ok {
			out = append(out, entry)
		}
	}
	return out
}

func handoffOpenChecklistCount(checklists []handoffChecklist) int {
	n := 0
	for _, entry := range checklists {
		n += len(entry.Items)
	}
	return n
}

type handoffReadStatus int

const (
	handoffReadOK handoffReadStatus = iota
	handoffReadMissing
	handoffReadUnreadable
)

// handoffReadRegularCapped reads one regular file of at most 1 MiB without
// following a link: a missing file, a non-regular entry (a symlink among
// them) and an oversized or unreadable file are three distinct answers.
func handoffReadRegularCapped(path string) ([]byte, handoffReadStatus) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, handoffReadMissing
		}
		return nil, handoffReadUnreadable
	}
	if !info.Mode().IsRegular() || info.Size() > handoffChecklistMaxBytes {
		return nil, handoffReadUnreadable
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > handoffChecklistMaxBytes {
		return nil, handoffReadUnreadable
	}
	return data, handoffReadOK
}

// handoffOrchestratorChecklist reads the caller's Claude Code task list:
// <config>/tasks/<CLAUDE_CODE_SESSION_ID>/*.json under CLAUDE_CONFIG_DIR
// (when absolute) else <home>/.claude. Only ids that are one safe path
// component are ever joined; anything else reads nothing.
func handoffOrchestratorChecklist(orchestratorName string, env platform.Env) handoffChecklist {
	agent := orchestratorName
	if agent == "" {
		agent = "orchestrator"
	}
	id := env.Get("CLAUDE_CODE_SESSION_ID")
	if id == "" || !platform.ValidStateComponent(id) {
		return handoffChecklist{Agent: agent, Source: "none", Items: []handoffChecklistItem{}, Unavailable: handoffChecklistNone}
	}
	config := env.Get("CLAUDE_CONFIG_DIR")
	if !filepath.IsAbs(config) {
		home := handoffEnvHome(env)
		if home == "" {
			return handoffChecklist{Agent: agent, Source: "claude-code", Items: []handoffChecklistItem{}, Unavailable: "tasks directory unreadable"}
		}
		config = filepath.Join(home, ".claude")
	}
	entry := handoffChecklist{Agent: agent, Source: "claude-code", Items: []handoffChecklistItem{}}
	dir := filepath.Join(config, "tasks", id)
	info, err := os.Lstat(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			entry.Unavailable = "tasks directory unreadable"
		}
		return entry
	}
	if !info.IsDir() {
		entry.Unavailable = "tasks directory unreadable"
		return entry
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			entry.Unavailable = "tasks directory unreadable"
		}
		return entry
	}
	type pending struct {
		item    handoffChecklistItem
		idText  string
		idNum   int64
		numeric bool
	}
	kept := []pending{}
	// Collect every open item first (bounded by the number of task files
	// read), then sort by id and only then cut to the item cap: capping
	// during the walk would keep the lexically first files, not the
	// lowest ids.
	filesRead := 0
	for _, file := range entries {
		name := file.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		if filesRead >= handoffChecklistMaxTaskFiles {
			if entry.Unavailable == "" {
				entry.Unavailable = "more than 2000 task files"
			}
			break
		}
		filesRead++
		data, status := handoffReadRegularCapped(filepath.Join(dir, name))
		if status != handoffReadOK {
			if entry.Unavailable == "" {
				entry.Unavailable = fmt.Sprintf("task file %s unreadable", name)
			}
			continue
		}
		var task struct {
			ID          json.RawMessage `json:"id"`
			Subject     string          `json:"subject"`
			Description string          `json:"description"`
			Status      string          `json:"status"`
		}
		if err := json.Unmarshal(data, &task); err != nil {
			// One bad file names itself; the other files are still read.
			if entry.Unavailable == "" {
				entry.Unavailable = fmt.Sprintf("task file %s is not valid JSON", name)
			}
			continue
		}
		if task.Status != "pending" && task.Status != "in_progress" {
			continue
		}
		text := printable(task.Subject)
		if description := printable(task.Description); description != "" {
			runes := []rune(description)
			if len(runes) > 300 {
				runes = runes[:300]
			}
			text += " — " + string(runes)
		}
		idText := handoffTaskIDText(task.ID)
		num, numErr := strconv.ParseInt(idText, 10, 64)
		kept = append(kept, pending{
			item:    handoffChecklistItem{Status: task.Status, Text: text},
			idText:  idText,
			idNum:   num,
			numeric: numErr == nil,
		})
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].numeric != kept[j].numeric {
			return kept[i].numeric
		}
		if kept[i].numeric && kept[i].idNum != kept[j].idNum {
			return kept[i].idNum < kept[j].idNum
		}
		return kept[i].idText < kept[j].idText
	})
	if len(kept) > handoffChecklistMaxItems {
		kept = kept[:handoffChecklistMaxItems]
		entry.Unavailable = fmt.Sprintf("truncated at %d items", handoffChecklistMaxItems)
	}
	for _, item := range kept {
		entry.Items = append(entry.Items, item.item)
	}
	return entry
}

func handoffTaskIDText(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err == nil {
			return decoded
		}
	}
	return text
}

// handoffEnvHome resolves the home directory from the given environment
// only: the primary variable for the platform, then the other one. Unlike
// platform.HomeDir it never exits the command.
func handoffEnvHome(env platform.Env) string {
	if platform.Current() == "win32" {
		if home := env.Get("USERPROFILE"); home != "" {
			return home
		}
	}
	if home := env.Get("HOME"); home != "" {
		return home
	}
	if platform.Current() != "win32" {
		return env.Get("USERPROFILE")
	}
	return ""
}

// handoffWorkerChecklist reads one worker's notes beside its report:
// <task_report>.notes.txt where the task-report-<agent>.json pointer's
// task_report names the report. No pointer or no notes file omits the
// worker; an unreadable notes file keeps the worker with Unavailable set.
func handoffWorkerChecklist(stateDir, agent string) (handoffChecklist, bool) {
	if !platform.ValidStateComponent(agent) {
		return handoffChecklist{}, false
	}
	pointerData, status := handoffReadRegularCapped(filepath.Join(stateDir, "task-report-"+agent+".json"))
	if status != handoffReadOK {
		return handoffChecklist{}, false
	}
	var pointer struct {
		TaskReport string `json:"task_report"`
	}
	if err := json.Unmarshal(pointerData, &pointer); err != nil || pointer.TaskReport == "" {
		return handoffChecklist{}, false
	}
	report := pointer.TaskReport
	if !filepath.IsAbs(report) {
		report = filepath.Join(stateDir, report)
	}
	entry := handoffChecklist{Agent: agent, Source: "notes", Items: []handoffChecklistItem{}}
	data, status := handoffReadRegularCapped(report + ".notes.txt")
	switch status {
	case handoffReadMissing:
		return handoffChecklist{}, false
	case handoffReadUnreadable:
		entry.Unavailable = "notes file unreadable"
		return entry, true
	}
	// Notes keep file order, so the cap is the only step that moves to the
	// end: collect every open line, then cut.
	for _, line := range strings.Split(string(data), "\n") {
		item, open, done := handoffNotesLine(line)
		if done || !open {
			continue
		}
		entry.Items = append(entry.Items, item)
	}
	if len(entry.Items) > handoffChecklistMaxItems {
		entry.Items = entry.Items[:handoffChecklistMaxItems]
		entry.Unavailable = fmt.Sprintf("truncated at %d items", handoffChecklistMaxItems)
	}
	return entry, true
}

// handoffNotesLine parses one canonical notes line: optional leading
// spaces, then "- [ ]" (pending), "- [~]" (in progress) or "- [x]" (done),
// a space and the text. Any other line is ignored.
func handoffNotesLine(line string) (handoffChecklistItem, bool, bool) {
	line = strings.TrimLeft(strings.TrimRight(line, "\r"), " \t")
	if len(line) < 5 || !strings.HasPrefix(line, "- [") || line[4] != ']' {
		return handoffChecklistItem{}, false, false
	}
	var status string
	done := false
	switch line[3] {
	case ' ':
		status = "pending"
	case '~':
		status = "in_progress"
	case 'x':
		done = true
	default:
		return handoffChecklistItem{}, false, false
	}
	rest := line[5:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return handoffChecklistItem{}, false, false
	}
	return handoffChecklistItem{Status: status, Text: printable(strings.TrimSpace(rest))}, !done, done
}
