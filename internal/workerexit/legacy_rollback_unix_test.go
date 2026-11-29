//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// legacyInstallRefusalFault installs the fixture fault in the re-executed
// wrapper process. A package-level seam set in the parent test process would
// not cross the exec boundary; every fault below is an injected fixture
// condition, never a change to production behavior.
func legacyInstallRefusalFault(root string) {
	waitChildArgv := func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Lstat(filepath.Join(os.Getenv(legacyChildDir), "argv.txt")); err == nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	switch os.Getenv(legacyFaultEnv) {
	case "before-listen":
		legacyBeforeListenHook = func() {
			_ = os.WriteFile(filepath.Join(root, SocketFile), []byte("foreign socket\n"), 0o600)
		}
	case "after-listen":
		legacyAfterListenHook = func() {
			_ = os.Remove(filepath.Join(root, SocketFile))
		}
	case "chmod":
		legacySocketChmodHook = func(string) error { return errors.New("injected chmod refusal") }
	case "nonce":
		legacyNonceReadHook = func([]byte) (int, error) {
			waitChildArgv()
			return 0, errors.New("injected entropy refusal")
		}
	case "pids":
		legacyIdentityHook = func(id *Identity) {
			waitChildArgv()
			id.ChildPID = 0
		}
	case "observation":
		legacyAfterChildStartHook = func(cmd *exec.Cmd) {
			waitChildArgv()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	case "wait-child":
		legacyAfterChildStartHook = func(*exec.Cmd) { waitChildArgv() }
	case "plan":
		legacyAfterChildStartHook = func(*exec.Cmd) {
			waitChildArgv()
			_ = os.Remove(filepath.Join(root, legacyGeminiLaunchFile))
		}
	case "receipt":
		legacyAfterChildStartHook = func(*exec.Cmd) {
			waitChildArgv()
			_ = os.WriteFile(filepath.Join(root, ReceiptFile), []byte("foreign receipt\n"), 0o600)
		}
	}
}

func assertNoLegacyClaim(t *testing.T, root string, preserveProof bool) {
	t.Helper()
	leaves := []string{claimName, filepath.Join(claimName, legacyClaimMarkerName)}
	if !preserveProof {
		leaves = append(leaves, filepath.Join(legacyProofDirName, legacyProofLeafNames[claimName]))
	}
	for _, leaf := range leaves {
		if _, err := os.Lstat(filepath.Join(root, leaf)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rollback left %s behind: %v", leaf, err)
		}
	}
}

func assertNoLegacyTempLeaf(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("publication left temporary leaf %s behind", entry.Name())
		}
	}
}

func assertLegacySameInode(t *testing.T, first, second string) {
	t.Helper()
	one, err := os.Lstat(first)
	if err != nil {
		t.Fatalf("stat %s: %v", first, err)
	}
	two, err := os.Lstat(second)
	if err != nil || !os.SameFile(one, two) {
		t.Fatalf("%s no longer pins %s: %v", second, first, err)
	}
}

func awaitLegacyRefusal(t *testing.T, root, fault string, extraEnv ...string) string {
	t.Helper()
	childDir := t.TempDir()
	if fault != "" {
		extraEnv = append(extraEnv, legacyFaultEnv+"="+fault)
	}
	wrapper := startLegacyWrapper(t, root, childDir, extraEnv...)
	_ = wrapper.Wait()
	if code := wrapper.ProcessState.ExitCode(); code != clientExitCode {
		t.Fatalf("wrapper exit=%d for fault %q, want %d", code, fault, clientExitCode)
	}
	return childDir
}

// TestLegacyGeminiChildStartRefusalRetiresClaim is the consumer-boundary
// assertion for the child-start rollback call: the child program is missing,
// so the supervisor must retire the claim it created before returning.
func TestLegacyGeminiChildStartRefusalRetiresClaim(t *testing.T) {
	root := ownedRoot(t)
	prepareLegacyTestRoot(t, root)
	missing := filepath.Join(root, "missing-child-program")
	childDir := awaitLegacyRefusal(t, root, "", legacyChildProg+"="+missing)
	assertNoLegacyClaim(t, root, false)
	assertNoLegacyTempLeaf(t, root)
	if _, err := os.Lstat(filepath.Join(childDir, "argv.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing child program was started: %v", err)
	}
}

// TestLegacyGeminiRefusalFixturesRetireClaim asserts the same rollback
// postcondition at each remaining supervisor refusal boundary. Every case
// injects a fixture condition and checks the exact leaf that must survive.
func TestLegacyGeminiRefusalFixturesRetireClaim(t *testing.T) {
	cases := []struct {
		name               string
		fault              string
		setup              func(*testing.T, string) func(*testing.T, string)
		childStarted       bool
		preserveClaimProof bool
	}{
		{name: "listen-refused", fault: "before-listen", setup: func(t *testing.T, root string) func(*testing.T, string) {
			return func(t *testing.T, root string) {
				body, err := os.ReadFile(filepath.Join(root, SocketFile))
				if err != nil || string(body) != "foreign socket\n" {
					t.Fatalf("the foreign socket leaf was changed: %q, %v", body, err)
				}
			}
		}},
		{name: "socket-stat-refused", fault: "after-listen"},
		{name: "socket-chmod-refused", fault: "chmod", setup: func(*testing.T, string) func(*testing.T, string) {
			return func(t *testing.T, root string) {
				if _, err := os.Lstat(filepath.Join(root, SocketFile)); err != nil {
					t.Fatalf("the bound socket was removed on refusal: %v", err)
				}
			}
		}},
		{name: "claim-marker-proof-collision", preserveClaimProof: true, setup: func(t *testing.T, root string) func(*testing.T, string) {
			foreign := filepath.Join(root, "foreign-claim-proof-target")
			if err := os.WriteFile(foreign, []byte("foreign claim proof\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(foreign, filepath.Join(root, legacyProofDirName, legacyProofLeafNames[claimName])); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T, root string) {
				assertLegacySameInode(t, foreign, filepath.Join(root, legacyProofDirName, legacyProofLeafNames[claimName]))
			}
		}},
		{name: "socket-proof-collision", setup: func(t *testing.T, root string) func(*testing.T, string) {
			foreign := filepath.Join(root, "foreign-socket-proof-target")
			if err := os.WriteFile(foreign, []byte("foreign socket proof\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(foreign, filepath.Join(root, legacyProofDirName, legacyProofLeafNames[SocketFile])); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T, root string) {
				assertLegacySameInode(t, foreign, filepath.Join(root, legacyProofDirName, legacyProofLeafNames[SocketFile]))
			}
		}},
		{name: "entropy-refused", fault: "nonce", childStarted: true},
		{name: "pid-check-refused", fault: "pids", childStarted: true},
		{name: "child-observation-refused", fault: "observation", childStarted: true},
		{name: "plan-read-refused", fault: "plan", childStarted: true, setup: func(*testing.T, string) func(*testing.T, string) {
			return func(t *testing.T, root string) {
				if _, err := os.Lstat(filepath.Join(root, legacyGeminiLaunchFile)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the fault left the plan in place: %v", err)
				}
			}
		}},
		{name: "child-identity-collision", fault: "wait-child", childStarted: true, setup: func(t *testing.T, root string) func(*testing.T, string) {
			leaf := filepath.Join(root, LegacyChildIdentityFile)
			if err := os.WriteFile(leaf, []byte("foreign child identity\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T, root string) {
				body, err := os.ReadFile(leaf)
				if err != nil || string(body) != "foreign child identity\n" {
					t.Fatalf("the foreign child identity was changed: %q, %v", body, err)
				}
			}
		}},
		{name: "receipt-collision", fault: "receipt", childStarted: true, setup: func(*testing.T, string) func(*testing.T, string) {
			return func(t *testing.T, root string) {
				body, err := os.ReadFile(filepath.Join(root, ReceiptFile))
				if err != nil || string(body) != "foreign receipt\n" {
					t.Fatalf("the foreign receipt was changed: %q, %v", body, err)
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := ownedRoot(t)
			prepareLegacyTestRoot(t, root)
			var check func(*testing.T, string)
			if tc.setup != nil {
				check = tc.setup(t, root)
			}
			childDir := awaitLegacyRefusal(t, root, tc.fault)
			assertNoLegacyClaim(t, root, tc.preserveClaimProof)
			assertNoLegacyTempLeaf(t, root)
			_, err := os.Lstat(filepath.Join(childDir, "argv.txt"))
			if tc.childStarted && err != nil {
				t.Fatalf("the child was not started before this refusal: %v", err)
			}
			if !tc.childStarted && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the child was started before a pre-start refusal: %v", err)
			}
			if check != nil {
				check(t, root)
			}
		})
	}
}

// TestLegacyGeminiChildIdentityRollbackRetiresOwnLeaf drives the producer
// directly: a colliding proof must leave the foreign proof intact and remove
// the exact child-identity leaf the producer created.
func TestLegacyGeminiChildIdentityRollbackRetiresOwnLeaf(t *testing.T) {
	root := ownedRoot(t)
	dir, err := legacyEnsureProofDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	foreign := filepath.Join(root, "foreign-identity-target")
	if err := os.WriteFile(foreign, []byte("foreign\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proof := filepath.Join(root, legacyProofDirName, legacyProofLeafNames[LegacyChildIdentityFile])
	if err := os.Link(foreign, proof); err != nil {
		t.Fatal(err)
	}
	proofInfo, err := os.Lstat(proof)
	if err != nil {
		t.Fatal(err)
	}
	valid := legacyChildIdentity{Version: Version, ChildPID: 101, Start: "start"}
	if err := writeLegacyChildIdentity(root, valid); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("child identity proof collision err=%v, want ErrUnavailable", err)
	}
	if _, err := os.Lstat(filepath.Join(root, LegacyChildIdentityFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the producer's child-identity leaf was left behind: %v", err)
	}
	after, err := os.Lstat(proof)
	if err != nil || !os.SameFile(proofInfo, after) {
		t.Fatalf("the foreign child-identity proof was changed: %v", err)
	}
}

func TestLegacyClaimMarkerProofFailureRetiresMarker(t *testing.T) {
	root := ownedRoot(t)
	dir, err := legacyEnsureProofDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	foreign := filepath.Join(root, "foreign-marker-target")
	if err := os.WriteFile(foreign, []byte("foreign claim marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proof := filepath.Join(root, legacyProofDirName, legacyProofLeafNames[claimName])
	if err := os.Link(foreign, proof); err != nil {
		t.Fatal(err)
	}
	proofInfo, err := os.Lstat(proof)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := claimRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	markerInfo, err := legacyClaimMarker(root)
	if err == nil {
		t.Fatal("a colliding claim-marker proof was adopted")
	}
	releaseLegacyClaim(root, claim, markerInfo)
	assertNoLegacyClaim(t, root, true)
	after, err := os.Lstat(proof)
	if err != nil || !os.SameFile(proofInfo, after) {
		t.Fatalf("the foreign claim-marker proof was changed: %v", err)
	}
}

func TestWriteLegacyCompletionProofFailureRetiresTemp(t *testing.T) {
	root := ownedRoot(t)
	dir, err := legacyEnsureProofDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	foreign := filepath.Join(root, "foreign-completion-target")
	if err := os.WriteFile(foreign, []byte("foreign completion proof\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proof := filepath.Join(root, legacyProofDirName, legacyProofLeafNames[LegacyCompletionFile])
	if err := os.Link(foreign, proof); err != nil {
		t.Fatal(err)
	}
	proofInfo, err := os.Lstat(proof)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeLegacyCompletion(root, legacyCompletionFixture()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("completion proof collision err=%v, want ErrUnavailable", err)
	}
	assertNoLegacyTempLeaf(t, root)
	if _, err := os.Lstat(filepath.Join(root, LegacyCompletionFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the failed publication published a completion leaf: %v", err)
	}
	after, err := os.Lstat(proof)
	if err != nil || !os.SameFile(proofInfo, after) {
		t.Fatalf("the foreign completion proof was changed: %v", err)
	}
}

// TestLegacyClaimRetirementDropsStaleProofWithOtherLeafKept checks the proof
// unlink immediately after the claim leaf retires: a different leaf keeps the
// proof directory alive, so only the later sweep could hide an omission.
func TestLegacyClaimRetirementDropsStaleProofWithOtherLeafKept(t *testing.T) {
	root := ownedRoot(t)
	dir, err := legacyEnsureProofDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	claimPath := filepath.Join(root, claimName)
	if err := os.Mkdir(claimPath, 0o700); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(claimPath, legacyClaimMarkerName)
	if err := os.WriteFile(markerPath, []byte("claim-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	claimProof := filepath.Join(root, legacyProofDirName, legacyProofLeafNames[claimName])
	if err := os.Link(markerPath, claimProof); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other-leaf")
	if err := os.WriteFile(other, []byte("other leaf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherProof := filepath.Join(root, legacyProofDirName, legacyProofLeafNames[SocketFile])
	if err := os.Link(other, otherProof); err != nil {
		t.Fatal(err)
	}
	leafInfo, err := os.Lstat(claimPath)
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyClaimLeafDiscard(dir, leafInfo, rootInfo, root); err != nil {
		t.Fatalf("claim retirement err=%v", err)
	}
	if _, err := os.Lstat(claimPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the retired claim directory survived: %v", err)
	}
	if _, err := os.Lstat(claimProof); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stale claim proof survived immediate retirement: %v", err)
	}
	assertLegacySameInode(t, other, otherProof)
	if _, err := os.Lstat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("the consumed marker survived: %v", err)
	}
}

func TestLegacyGeminiPrepareLateProofRefusalsCloseHandle(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proof string
	}{
		{name: "plan-proof-collision", proof: legacyProofLeafNames[legacyGeminiLaunchFile]},
		{name: "alias-proof-collision", proof: legacyProofLeafNames["gemini"]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, executable, probe := legacyLauncherFixture(t)
			foreign := filepath.Join(root, "foreign-proof-target")
			if err := os.WriteFile(foreign, []byte("foreign proof\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var captured *os.Root
			legacyPrepareProofDirHook = func(dir *os.Root) {
				captured = dir
				_ = os.Link(foreign, filepath.Join(root, legacyProofDirName, tc.proof))
			}
			defer func() { legacyPrepareProofDirHook = nil }()
			if err := PrepareLegacyGeminiLauncher(root, executable, probe); err == nil {
				t.Fatal("prepare adopted a colliding late proof")
			}
			if captured == nil {
				t.Fatal("the proof handle was never observed")
			}
			if _, err := captured.Stat("."); err == nil {
				t.Fatal("the proof handle was left open after a late refusal")
			}
			assertLegacySameInode(t, foreign, filepath.Join(root, legacyProofDirName, tc.proof))
		})
	}
}

func legacyRecordedIndexFixture(t *testing.T, stateDir string) *LegacyLaunch {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := PrepareLegacyLaunch(stateDir, "workspace", "/bin/echo", exe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(launch.Root) })
	launch.Identity = legacyCompletionFixture().Identity
	launch.PGID = launch.Identity.SupervisorPID
	if err := RecordLegacyLaunch(stateDir, launch.Identity.Terminal, launch); err != nil {
		t.Fatal(err)
	}
	return launch
}

func assertLegacyIndexHandleClosed(t *testing.T, stateDir string, want error, call func() error) {
	t.Helper()
	var captured *os.File
	legacyIndexOpenHook = func(file *os.File) { captured = file }
	defer func() { legacyIndexOpenHook = nil }()
	err := call()
	if want == nil && err != nil {
		t.Fatalf("index call err=%v, want nil", err)
	}
	if want != nil && !errors.Is(err, want) {
		t.Fatalf("index call err=%v, want %v", err, want)
	}
	if captured == nil {
		t.Fatal("the index handle was never observed")
	}
	if _, err := captured.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the index handle was not closed before return: %v", err)
	}
}

func TestLegacyIndexHandleClosedOnReadAndReturn(t *testing.T) {
	t.Run("invalid-read", func(t *testing.T) {
		stateDir := t.TempDir()
		path, err := legacyIndexPath(stateDir, legacyTerminal)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not an index\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		assertLegacyIndexHandleClosed(t, stateDir, ErrUnreadable, func() error {
			_, err := openLegacyIndex(stateDir, legacyTerminal)
			return err
		})
	})
	t.Run("lookup-return", func(t *testing.T) {
		stateDir := t.TempDir()
		launch := legacyRecordedIndexFixture(t, stateDir)
		assertLegacyIndexHandleClosed(t, stateDir, nil, func() error {
			_, err := LookupLegacyLaunch(stateDir, launch.Identity.Terminal)
			return err
		})
	})
	t.Run("discard-refusal", func(t *testing.T) {
		stateDir := t.TempDir()
		launch := legacyRecordedIndexFixture(t, stateDir)
		assertLegacyIndexHandleClosed(t, stateDir, ErrMismatched, func() error {
			_, err := DiscardLegacyLaunch(stateDir, launch.Identity.Terminal, "other-id")
			return err
		})
	})
	t.Run("remove-refusal", func(t *testing.T) {
		stateDir := t.TempDir()
		launch := legacyRecordedIndexFixture(t, stateDir)
		assertLegacyIndexHandleClosed(t, stateDir, ErrMismatched, func() error {
			return RemoveLegacyLaunch(stateDir, launch.Identity.Terminal, "other-id")
		})
	})
}
