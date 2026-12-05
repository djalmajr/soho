package hcbackend

import (
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestLabelSetsOneLabelThroughHcLabel pins the wrapper: one `hc label
// <address> <key>=<value>` call with the placed --json, and its success.
func TestLabelSetsOneLabelThroughHcLabel(t *testing.T) {
	env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"label", "tnew", "soho.session=sX", "--json"}}})
	if err := Label(env, "tnew", "soho.session", "sX"); err != nil {
		t.Fatalf("Label: %v", err)
	}
	got := calls()
	if len(got) != 1 || !reflect.DeepEqual(got[0].Argv, []string{"label", "tnew", "soho.session=sX", "--json"}) {
		t.Fatalf("calls: %+v", got)
	}
}

// TestLabelRefusalsStayLocal: an invalid address, an empty key or value and
// a value with a line break refuse before any hc launch.
func TestLabelRefusalsStayLocal(t *testing.T) {
	for name, tc := range map[string]struct{ address, key, value string }{
		"hostile-address": {address: "t1; rm", key: "soho.session", value: "sX"},
		"traversal":       {address: "../../etc", key: "soho.session", value: "sX"},
		"uppercase":       {address: "T1", key: "soho.session", value: "sX"},
		"empty-key":       {address: "t1", key: "", value: "sX"},
		"empty-value":     {address: "t1", key: "soho.session", value: ""},
		"line-break":      {address: "t1", key: "soho.session", value: "s\nX"},
	} {
		t.Run(name, func(t *testing.T) {
			env, calls := fakeHc(t, nil)
			if err := Label(env, tc.address, tc.key, tc.value); err == nil {
				t.Fatalf("expected a refusal, got nil")
			}
			if got := calls(); len(got) != 0 {
				t.Fatalf("hc calls: %+v", got)
			}
		})
	}
}

// TestLabelReportsTheHcFailure: a non-zero hc exit surfaces as the client's
// error text, never as success.
func TestLabelReportsTheHcFailure(t *testing.T) {
	env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"label", "tnew", "soho.session=sX", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}})
	err := Label(env, "tnew", "soho.session", "sX")
	if err == nil || !strings.Contains(err.Error(), "no such terminal") {
		t.Fatalf("err: %v", err)
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("calls: %+v", got)
	}
}
