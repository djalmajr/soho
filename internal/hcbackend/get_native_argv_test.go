package hcbackend

import (
	"context"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// Get projects the argv of the same record it read. Absent or malformed
// vectors stay nil; nothing is split from a string or read from configuration.
func TestGetNativeArgv(t *testing.T) {
	target := transport.Target{ID: "t7"}
	cases := []struct {
		name string
		json string
		want []string
	}{
		{"exact vector", `{"address":"t7","state":"live","pid":50516,"argv":["/bin/omp","--config","/private/state/skills/omp-managed-v3.yml","-e","/private/state/omp-events/abcdef0123456789abcdef0123456789/observer-v1.ts"]}`,
			[]string{"/bin/omp", "--config", "/private/state/skills/omp-managed-v3.yml", "-e", "/private/state/omp-events/abcdef0123456789abcdef0123456789/observer-v1.ts"}},
		{"empty vector is not absent", `{"address":"t7","state":"live","argv":[]}`, []string{}},
		{"missing", `{"address":"t7","state":"live"}`, nil},
		{"null", `{"address":"t7","state":"live","argv":null}`, nil},
		{"not an array", `{"address":"t7","state":"live","argv":"--config x"}`, nil},
		{"non-string member", `{"address":"t7","state":"live","argv":["omp",7,"-e"]}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: tc.json}})
			b := &backend{env: env, client: hc.New(env)}
			rep := b.Get(context.Background(), target, transport.Call{})
			if rep.Err != nil || !rep.Valid {
				t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
			}
			if !reflect.DeepEqual(rep.Value.NativeArgv, tc.want) {
				t.Fatalf("NativeArgv=%#v want %#v", rep.Value.NativeArgv, tc.want)
			}
			wantArgv(t, calls(), [][]string{{"get", "t7", "--json"}})
		})
	}
}
