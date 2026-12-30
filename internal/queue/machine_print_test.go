//go:build !windows

package queue

import (
	"bytes"
	"testing"
	"time"
)

// F5: same Kind, different numbers within 60s prints once; a
// different Kind prints a second line.
func TestMachineWaitPrinterRepetition(t *testing.T) {
	p := NewMachineWaitPrinter("soho queue: ")
	fixed := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return fixed }
	var out bytes.Buffer
	load := func(reason string) Position {
		return Position{Rank: 0, Waiting: 1, Machine: MachineState{Held: true, Kind: "load", Reason: reason}}
	}
	if !p.OnWait(&out, load("load 60.2 over 18.0")) {
		t.Fatal("load refusal not handled")
	}
	if !p.OnWait(&out, load("load 99.9 over 18.0")) {
		t.Fatal("second load refusal not handled")
	}
	if got := bytes.Count(out.Bytes(), []byte("machine busy:")); got != 1 {
		t.Fatalf("lines=%d out=%q, want exactly one for two load numbers", got, out.String())
	}
	if !p.OnWait(&out, Position{Rank: 0, Waiting: 1, Machine: MachineState{Held: true, Kind: "memory", Reason: "memory pressure warn"}}) {
		t.Fatal("memory refusal not handled")
	}
	if got := bytes.Count(out.Bytes(), []byte("machine busy:")); got != 2 {
		t.Fatalf("lines=%d out=%q, want a second line for a new Kind", got, out.String())
	}
	// After 60s the same Kind prints again.
	p.now = func() time.Time { return fixed.Add(61 * time.Second) }
	_ = p.OnWait(&out, load("load 60.2 over 18.0"))
	if got := bytes.Count(out.Bytes(), []byte("machine busy:")); got != 3 {
		t.Fatalf("lines=%d out=%q, want a repeat after 60s", got, out.String())
	}
	// Unknown warns once.
	p2 := NewMachineWaitPrinter("soho: gate: ")
	unknown := Position{Machine: MachineState{Unknown: true, UnknownWhat: "load"}}
	_ = p2.OnWait(&out, unknown)
	_ = p2.OnWait(&out, unknown)
	if got := bytes.Count(out.Bytes(), []byte("warning: machine pressure load unavailable")); got != 1 {
		t.Fatalf("unknown warnings=%d out=%q, want exactly one", got, out.String())
	}
	// Exceeded prints once per hold, with value and limit.
	p.Exceeded(&out, &Hold{MachineExceeded: true, MachineWaited: 5 * time.Minute}, 5*time.Minute)
	if !bytes.Contains(out.Bytes(), []byte("machine busy for 5m0s over queue_pressure_wait_minutes 5m0s; starting anyway")) {
		t.Fatalf("out=%q, want the starting-anyway line", out.String())
	}
}

// F1.1: the gate prints only machine-busy lines, through the
// same printer, keyed by Kind: moving load numbers print once.
func TestMachineWaitPrinterGateRepetition(t *testing.T) {
	p := NewMachineWaitPrinter("soho: gate: ")
	fixed := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return fixed }
	var out bytes.Buffer
	for _, reason := range []string{"load 60.2 over 18.0", "load 88.4 over 18.0", "load 99.9 over 18.0"} {
		if !p.OnWait(&out, Position{Rank: 0, Waiting: 1, Machine: MachineState{Held: true, Kind: "load", Reason: reason}}) {
			t.Fatal("gate load refusal not handled")
		}
	}
	if got := bytes.Count(out.Bytes(), []byte("machine busy:")); got != 1 {
		t.Fatalf("lines=%d out=%q, want exactly one for moving load numbers", got, out.String())
	}
}
