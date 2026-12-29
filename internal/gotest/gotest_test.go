package gotest

import (
	"strings"
	"testing"
)

func TestIsGoTestRunCommand(t *testing.T) {
	cases := map[string]bool{
		"go test ./x/ -run TestA":              true,
		"go test ./x/":                         true,
		"go -C sub test ./x/ -run TestA":       true,
		"go -C=sub test ./x/ -run TestA":       true,
		"go -C sub test ./x/":                  true,
		"./wrap.sh /tree test ./x/ -run TestA": true,
		"./wrap.sh /tree test ./x/":            false,
		"go vet ./x/ -run TestA":               false,
		"true":                                 false,
		"go test":                              true,
	}
	for command, want := range cases {
		if got := IsGoTestRunCommand(strings.Fields(command)); got != want {
			t.Errorf("IsGoTestRunCommand(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestNoTestRanForms(t *testing.T) {
	argv := strings.Fields("go test ./x/ -run Nothing")
	if !NoTestRan(argv, "ok  \texample/x\t0.01s [no tests to run]\n") {
		t.Error("text no-run not detected")
	}
	if NoTestRan(argv, "ok  \texample/x\t0.02s\nok  \texample/y\t0.01s [no tests to run]\n") {
		t.Error("mixed packages must count as ran")
	}
	if NoTestRan(argv, "testing: warning: no tests to run\nok  \texample/x\t0.01s\n") {
		t.Error("ok line after warning must count as ran")
	}
	jsonArgv := strings.Fields("go test -json ./x/ -run Nothing")
	if !NoTestRan(jsonArgv, "{\"Action\":\"pass\",\"Package\":\"example/x\",\"Elapsed\":0.01}\n") {
		t.Error("json package pass only must be a no-run")
	}
	if NoTestRan(jsonArgv, "{\"Action\":\"run\",\"Package\":\"example/x\",\"Test\":\"TestA\"}\n{\"Action\":\"pass\",\"Package\":\"example/x\",\"Test\":\"TestA\"}\n") {
		t.Error("json test event must count as ran")
	}
	if !NoTestRan(jsonArgv, "{\"Action\":\"skip\",\"Package\":\"example/x\",\"Test\":\"TestSkipped\",\"Elapsed\":0}\n{\"Action\":\"pass\",\"Package\":\"example/x\",\"Elapsed\":0.01}\n") {
		t.Error("json test-level skip only must be a no-run")
	}
}
