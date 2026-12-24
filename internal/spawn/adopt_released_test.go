package spawn

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

type adoptUnit struct {
	cwd, sd string
	env     platform.Env
	ctx     *core.Config
	overCap string // what the last adopt returned
}

// newAdoptUnit lists worker at t7 and other at t8, both idle children of the
// caller, with worker released and other in the roster.
func newAdoptUnit(t *testing.T, worker, other []string) *adoptUnit {
	t.Helper()
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "")
	sd := filepath.Join(state, "sX")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	listing := `{"terminals":[{"address":"t7","name":"build-2","state":"live","parent":"t1","status":{"state":"idle"}},{"address":"t8","name":"other","state":"live","parent":"t1","status":{"state":"idle"}}]}`
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: hcCallerTerminal},
		{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","name":"build-2","state":"live","status":{"state":"idle"}}`},
		{Argv: []string{"get", "other", "--json"}, Stdout: `{"address":"t8","name":"other","state":"live","status":{"state":"idle"}}`},
		{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: listing},
	}
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(strings.Join(other, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "released-panes.tsv"), []byte(releasedRegistryLine("build-2", "t7", "grok", strings.Join(worker, "\t"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &adoptUnit{cwd: cwd, sd: sd, env: env, ctx: ctx}
}

func adoptUnitRow(name, pane, role, mark string) []string {
	return []string{name, pane, "grok", role, "xai", "1", "/tmp/work", "20261223T100000", "grok-model", "auto", role, "", mark, "", "high", "none"}
}

func (u *adoptUnit) adopt(t *testing.T) (code int, stderr string) {
	t.Helper()
	old := platform.Stderr
	var out bytes.Buffer
	platform.Stderr = &out
	defer func() {
		platform.Stderr = old
		stderr = out.String()
		if value := recover(); value != nil {
			exit, ok := value.(*platform.ExitError)
			if !ok {
				panic(value)
			}
			code, stderr = exit.Code, stderr+exit.Msg
		}
	}()
	u.overCap = AdoptReleasedWorker("dispatch", "nothing was sent", backend.New(u.env), u.sd, "build-2", u.ctx, u.env, u.cwd)
	return 0, ""
}

// SOH-992: the warning counts the other live workers on the model, and the
// worker comes back in every case.
func TestAdoptWarnsAboutTheModelCap(t *testing.T) {
	model := func(row []string, model string) []string {
		row[8] = model
		return row
	}
	const over = "dispatch: model 'grok-model' already has 1 live workers (model_cap 1)"
	for _, tc := range []struct{ name, limit, mine, other, want string }{
		{"another worker on the model", "1", "grok-model", "grok-model", over},
		{"the only worker on the model", "1", "grok-model", "other-model", ""},
		{"one more fits", "2", "grok-model", "grok-model", ""},
		{"off", "off", "grok-model", "grok-model", ""},
		{"no model in the row", "1", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := model(adoptUnitRow("build-2", "t7", "worker", ""), tc.mine)
			u := newAdoptUnit(t, worker, model(adoptUnitRow("other", "t8", "worker", ""), tc.other))
			u.env["SOHO_MODEL_CAP"] = tc.limit
			code, stderr := u.adopt(t)
			if code != 0 || u.overCap != tc.want {
				t.Fatalf("code=%d stderr=%q warning=%q want %q", code, stderr, u.overCap, tc.want)
			}
			if row := core.RosterLine(u.sd, "build-2"); row != strings.Join(worker, "\t") {
				t.Fatalf("roster row=%q", row)
			}
		})
	}
}

// Another command wrote the roster row, and stopped before it dropped the
// registry row, while this one waited for the worker's lock.
func TestReadoptChecksTheRosterAgainUnderTheLock(t *testing.T) {
	worker, other := adoptUnitRow("build-2", "t7", "worker", ""), adoptUnitRow("other", "t8", "worker", "")
	u := newAdoptUnit(t, worker, other)
	held := false
	readoptLifecycleLock = func(sd, name string) (func(), error) {
		unlock, err := core.LockWorkerLifecycle(sd, name)
		core.RosterAppend(sd, worker)
		held = true
		return unlock, err
	}
	t.Cleanup(func() { readoptLifecycleLock = core.LockWorkerLifecycle })
	code, stderr := u.adopt(t)
	if code != 0 || stderr != "" || !held {
		t.Fatalf("code=%d stderr=%q held=%v", code, stderr, held)
	}
	if rows := core.RosterRows(u.sd); len(rows) != 2 || rows[1] != strings.Join(worker, "\t") {
		t.Fatalf("roster rows=%q, want one row per name", rows)
	}
}

// The registry write asks Core about each pane before it drops a row, so a gate
// on that call shows the disk between the two writes: a crash there keeps both
// rows, never none.
func TestReadoptWritesTheRosterBeforeItForgets(t *testing.T) {
	worker := adoptUnitRow("build-2", "t7", "worker", "")
	u := newAdoptUnit(t, worker, adoptUnitRow("other", "t8", "worker", ""))
	bin := u.env["PATH"]
	gate := filepath.Join(bin, "forget-go")
	open := func() { _ = os.WriteFile(gate, nil, 0o600) }
	t.Cleanup(open)
	config := filepath.Join(bin, "hc.json")
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var script map[string]any
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}
	var rules []fakecli.Rule
	encoded, err := json.Marshal(script["rules"])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &rules); err != nil {
		t.Fatal(err)
	}
	for i := range rules {
		if len(rules[i].Argv) > 1 && rules[i].Argv[1] == "t7" {
			rules[i].WaitFile = gate
		}
	}
	script["rules"] = rules
	if raw, err = json.Marshal(script); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		code, _ := u.adopt(t)
		done <- code
	}()
	deadline := time.Now().Add(20 * time.Second)
	for asked := false; !asked; {
		for _, call := range hcCallLog(t, bin) {
			asked = asked || len(call.Argv) > 1 && call.Argv[0] == "get" && call.Argv[1] == "t7"
		}
		if !asked && time.Now().After(deadline) {
			t.Fatal("the registry write never asked about the pane")
		}
		time.Sleep(5 * time.Millisecond)
	}
	row := core.RosterLine(u.sd, "build-2")
	registered := core.ReleasedPaneInDir(u.sd, "t7")
	open()
	if code := <-done; code != 0 || row != strings.Join(worker, "\t") || !registered {
		t.Fatalf("code=%d between the writes: roster row=%q registry row kept=%v", code, row, registered)
	}
	if core.ReleasedPaneInDir(u.sd, "t7") {
		t.Fatal("the registry row survived the adoption")
	}
}

func TestReadoptCapacityByLane(t *testing.T) {
	for _, tc := range []struct {
		name, role, mark, otherMark string
		env                         platform.Env
		code                        int
		want                        string
	}{
		{name: "outside the lanes takes no slot", role: "auditor", env: platform.Env{"SOHO_MAX_WORKERS": "1"}},
		{name: "temporary worker uses the extra slot", role: "reviewer", mark: "burst", env: platform.Env{"SOHO_PANE_MODE": "flex", "SOHO_FLEX_EXTRA": "1"}},
		{name: "no extra slot is free", role: "reviewer", mark: "burst", otherMark: "burst", env: platform.Env{"SOHO_PANE_MODE": "flex", "SOHO_FLEX_EXTRA": "1"}, code: 10, want: "lane 'review' is full (1 of 1: other)"},
		{name: "ordinary worker does not use the extra slot", role: "reviewer", env: platform.Env{"SOHO_PANE_MODE": "flex", "SOHO_FLEX_EXTRA": "1"}, code: 10, want: "lane 'review' is full (1 of 1: other)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := adoptUnitRow("build-2", "t7", tc.role, tc.mark)
			u := newAdoptUnit(t, worker, adoptUnitRow("other", "t8", "reviewer", tc.otherMark))
			u.env["SOHO_LANES"] = "on"
			for key, value := range tc.env {
				u.env[key] = value
			}
			code, stderr := u.adopt(t)
			row := core.RosterLine(u.sd, "build-2")
			if code != tc.code || !strings.Contains(stderr, tc.want) {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			if tc.code == 0 && row != strings.Join(worker, "\t") || tc.code != 0 && row != "" {
				t.Fatalf("roster row=%q", row)
			}
		})
	}
}
