package ompevents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanupRemovesOwnedModelReceiptTempOnly(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	observer, _, generation, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(observer)
	if !WriteLaunchState(context.Background(), state, "worker", LaunchState{
		Generation: generation, EventFile: filepath.Join(dir, "events.jsonl"), Terminal: "t7"}) {
		t.Fatal("binding was not written")
	}
	nonce := "0123456789abcdef0123456789abcdef"
	owned := "model-receipt.json.tmp-" + nonce
	if err := os.WriteFile(filepath.Join(dir, owned), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := "model-receipt.json.tmp-" + strings.Repeat("x", 32)
	if err := os.WriteFile(filepath.Join(dir, foreign), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Cleanup(context.Background(), state, "worker", generation) {
		t.Fatal("cleanup accepted a non-hex model receipt temp")
	}
	if _, err := os.Stat(filepath.Join(dir, foreign)); err != nil {
		t.Fatalf("foreign temp was removed: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, foreign)); err != nil {
		t.Fatal(err)
	}
	if !Cleanup(context.Background(), state, "worker", generation) {
		t.Fatal("cleanup refused the bounded owned model receipt temp")
	}
	if _, err := os.Stat(owned); !os.IsNotExist(err) {
		t.Fatalf("owned temp survived cleanup: %v", err)
	}
}

func TestOwnedModelTempRequiresExactNonce(t *testing.T) {
	prefix := "model-request.json.tmp-"
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{prefix + "0123456789abcdef0123456789abcdef", true},
		{prefix + "0123456789abcdef0123456789abcde", false},
		{prefix + strings.Repeat("g", 32), false},
		{"model-receipt.json.tmp-0123456789abcdef0123456789abcdef", false},
	} {
		if got := ownedModelTemp(tc.name, prefix); got != tc.ok {
			t.Fatalf("ownedModelTemp(%q)=%v want %v", tc.name, got, tc.ok)
		}
	}
}
