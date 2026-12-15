package hcbackend

// SOH-496: under the ready guard, a startup refusal is recognized whether
// its subject is the worker's name or its resolved address.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

func TestSoh496ReadyGuardRefusalSubjectSpellings(t *testing.T) {
	const resolved = `{"address":"t7","name":"worker","state":"live","status":{"state":"working"}}`
	for _, tc := range []struct {
		name    string
		subject string
		refuse  bool
	}{
		{name: "subject is the address", subject: "t7", refuse: true},
		{name: "subject is the name", subject: "worker", refuse: true},
		{name: "subject is another terminal", subject: "t99", refuse: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := tc.subject + " is still starting: its output has not settled"
			hint := "nothing was typed; check hc read " + tc.subject + ", then retry"
			stderr, err := json.Marshal(map[string]any{"error": map[string]string{"kind": "unavailable", "message": message, "hint": hint}})
			if err != nil {
				t.Fatal(err)
			}
			rules := probeRules("", sendHelpNew, schemaDoc(`"idle","working","ready"`, true, false))
			rules = append(rules,
				fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: resolved},
				fakecli.Rule{Argv: readySendArgv("worker", sendPrompt), Code: 5, Stderr: string(stderr)},
			)
			env, _ := fakeHc(t, rules)
			b := &backend{env: env, client: hc.New(env)}
			rep := b.Send(context.Background(), transport.Target{ID: "worker"}, transport.Send{Text: sendPrompt}, transport.Call{})
			if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable {
				t.Fatalf("rep=%+v, want unavailable", rep)
			}
			if got := SendRefusedBeforeWrite(rep.Err); got != tc.refuse {
				t.Fatalf("SendRefusedBeforeWrite=%v, want %v (err=%+v)", got, tc.refuse, rep.Err)
			}
		})
	}
}
