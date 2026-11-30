package hcbackend

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const piNormalExitRecord = `{"address":"t7","state":"finished","reason":"exited","exit_code":0,"signal":null}`

func removeOnlyFixture(t *testing.T, observation fakecli.Rule) *backend {
	t.Helper()
	observation.Argv = []string{"get", "t7", "--json"}
	observation.ArgvPrefix = true
	observation.Call = 2
	env, _ := fakeHc(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: piNormalExitRecord},
		observation,
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: piNormalExitRecord},
		// A non-not-found rm result stands in for a lost acknowledgement.
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Code: 1, Stderr: ""},
	})
	return &backend{env: env, client: hc.New(env)}
}

func TestRemoveOnlyAcceptsAuthoritativeGoneAfterLostAcknowledgement(t *testing.T) {
	b := removeOnlyFixture(t, fakecli.Rule{
		Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`,
	})
	rep := b.RemoveOnly(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
	if rep.Err != nil || !rep.Valid || !rep.Value {
		t.Fatalf("rep: %+v want a successful scoped removal", rep)
	}
}

func TestRemoveOnlyKeepsStateWhenObservationIsNotGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule fakecli.Rule
	}{
		{"present", fakecli.Rule{Stdout: piNormalExitRecord}},
		{"unreadable", fakecli.Rule{Code: 1, Stderr: `{"error":{"kind":"internal","message":"core exploded"}}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := removeOnlyFixture(t, tc.rule)
			rep := b.RemoveOnly(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
			if rep.Err == nil || rep.Value || !strings.Contains(rep.Err.Message, "removal outcome was not proven") {
				t.Fatalf("rep: %+v want an unproven removal refusal", rep)
			}
		})
	}
}

func TestDepartureReportsExpiredContext(t *testing.T) {
	env, _ := fakeHc(t, nil)
	b := &backend{env: env, client: hc.New(env)}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	rep := b.Departure(ctx, transport.Target{ID: "t7"}, transport.Call{})
	if rep.Err == nil || !strings.Contains(rep.Err.Message, "deadline exceeded") {
		t.Fatalf("rep: %+v want an explicit deadline message", rep)
	}
}
