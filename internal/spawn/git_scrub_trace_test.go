package spawn

// SOH-879: the shared scrub (gitenv) drops the trace family, so an
// inherited GIT_TRACE pointing at a file cannot make a spawn-side probe
// write trace output. The probe test asserts the file is never written
// through the production probe, with the documented Git names as the
// oracle — not the production list — so dropping the family from the list
// fails here.

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWorkerRepoRootTraceEnvWritesNoTraceFile: the {repo_root} probe runs
// Git with the scrubbed environment, so an inherited GIT_TRACE or
// GIT_TRACE2_EVENT naming a file writes no trace file there and the probe
// still answers the worker cwd's own root.
func TestWorkerRepoRootTraceEnvWritesNoTraceFile(t *testing.T) {
	root := t.TempDir()
	worker := filepath.Join(root, "worker")
	workerEnvProbeInitRepo(t, worker)
	clean := workerEnvProbeGitEnv(t)
	if got := workerRepoRoot(clean, worker); !workerEnvProbeSamePath(got, worker) {
		t.Fatalf("clean control root = %q, want the worker cwd root %q", got, worker)
	}
	for _, name := range []string{"GIT_TRACE", "GIT_TRACE2_EVENT"} {
		t.Run(name, func(t *testing.T) {
			trace := filepath.Join(root, name+".trace")
			hostile := clean.Clone()
			hostile[name] = trace
			got := workerRepoRoot(hostile, worker)
			if !workerEnvProbeSamePath(got, worker) {
				t.Fatalf("%s changed the probe answer: root=%q, want %q", name, got, worker)
			}
			if _, err := os.Stat(trace); !os.IsNotExist(err) {
				t.Fatalf("%s=%s reached git: the trace file exists (stat err=%v)", name, trace, err)
			}
		})
	}
}
