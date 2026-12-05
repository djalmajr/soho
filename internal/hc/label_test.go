package hc

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// TestLabelRunsHcLabelWithThePlacedJSON pins the wrapper's argv: `hc label
// <target> k=v...` with --json placed like every other client call, and the
// exit-0 contract of Run.
func TestLabelRunsHcLabelWithThePlacedJSON(t *testing.T) {
	var got [][]string
	status := 0
	c := &Client{
		Env: platform.Env{"PATH": t.TempDir()},
		Launch: func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
			got = append(got, args)
			return platform.RunResult{Status: &status, Stdout: "{}"}
		},
	}
	if err := c.Label(context.Background(), "tnew", "soho.session=sX"); err != nil {
		t.Fatalf("Label: %v", err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], []string{"label", "tnew", "soho.session=sX", "--json"}) {
		t.Fatalf("argv: %v", got)
	}
}

// TestLabelMapsTheHcError keeps the client's error mapping: a non-zero exit
// is the decoded *Error, and the stdout is not consumed as a success.
func TestLabelMapsTheHcError(t *testing.T) {
	code := 9
	c := &Client{
		Env: platform.Env{"PATH": t.TempDir()},
		Launch: func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
			return platform.RunResult{Status: &code, Stderr: `{"error":{"kind":"not_found","message":"no such terminal","hint":""}}`}
		},
	}
	err := c.Label(context.Background(), "tnew", "soho.session=sX")
	var hcErr *Error
	if !errors.As(err, &hcErr) || hcErr.Exit != 9 || hcErr.Kind != "not_found" {
		t.Fatalf("err: %v (%#v)", err, hcErr)
	}
}

// TestLabelRefusalsStartNoLaunch: an empty target, no pair and a pair
// without the k=v form refuse before any launch.
func TestLabelRefusalsStartNoLaunch(t *testing.T) {
	launched := false
	c := &Client{
		Env: platform.Env{"PATH": t.TempDir()},
		Launch: func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
			launched = true
			return platform.RunResult{}
		},
	}
	if err := c.Label(context.Background(), "", "soho.session=sX"); err == nil {
		t.Fatal("empty target must refuse")
	}
	if err := c.Label(context.Background(), "tnew"); err == nil {
		t.Fatal("no pair must refuse")
	}
	if err := c.Label(context.Background(), "tnew", "soho.session"); err == nil {
		t.Fatal("a pair without = must refuse")
	}
	if err := c.Label(context.Background(), "tnew", ""); err == nil {
		t.Fatal("an empty pair must refuse")
	}
	if launched {
		t.Fatal("a refusal must not launch hc")
	}
}
