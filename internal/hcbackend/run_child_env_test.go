package hcbackend

// SOH-694: RunChild hands the run's Env to the terminal.run request as
// EnvOverrides; a run without Env keeps the request exactly as before (the
// mandatory SOHO_TRANSPORT=hc alone).

import (
	"context"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/transport"
)

func TestRunChildEnvForwarded(t *testing.T) { // mutation: the Env -> EnvOverrides mapping is dropped
	for _, tc := range []struct {
		name string
		env  map[string]string
		want map[string]any
	}{
		{"nil Env keeps the mandatory entry alone", nil, map[string]any{"SOHO_TRANSPORT": "hc"}},
		{"empty Env keeps the mandatory entry alone", map[string]string{}, map[string]any{"SOHO_TRANSPORT": "hc"}},
		{"Env entries ride alongside the mandatory entry", map[string]string{"PATH": "/fixture/caller-bin:/fixture/sys-bin"}, map[string]any{"SOHO_TRANSPORT": "hc", "PATH": "/fixture/caller-bin:/fixture/sys-bin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, conn, _ := startEnv(t, nil)
			b := newBackend(env, conn)
			rep := b.RunChild(context.Background(), transport.ChildRun{Name: "verify-w1-1", Program: "/x", Cwd: "/p", Env: tc.env}, transport.Call{})
			if rep.Err != nil || !rep.Valid {
				t.Fatalf("rep: %+v", rep)
			}
			_, params := parseTerminalRunReq(t, conn.getWritten())
			if !reflect.DeepEqual(params["env"], tc.want) {
				t.Fatalf("env=%v want %v", params["env"], tc.want)
			}
		})
	}
}
