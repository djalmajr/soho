package setup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func soh255Target(t *testing.T, root string) string {
	t.Helper()
	canon, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("canonicalize root: %v", err)
	}
	return filepath.Join(canon, "VALIDATION.md")
}

func soh255TemplateBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", "VALIDATION.md"))
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("template is empty")
	}
	return data
}

func TestSoh255SetupCreatesValidationFile(t *testing.T) {
	root, env, ctx := setupWriteFixture(t)
	target := soh255Target(t, root)
	code, stdout, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup code=%d msg=%q out=%q", code, msg, stdout)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("VALIDATION.md not created: %v (out=%q)", err, stdout)
	}
	if !bytes.Equal(data, soh255TemplateBytes(t)) {
		t.Fatalf("created bytes differ from template (%d bytes)", len(data))
	}
	if !strings.Contains(stdout, "created: "+target) {
		t.Fatalf("stdout lacks the creation line for %s: %q", target, stdout)
	}
	// A second setup finds the file and prints nothing new about it.
	code, stdout, msg = runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("second setup code=%d msg=%q", code, msg)
	}
	if strings.Contains(stdout, "created: "+target) {
		t.Fatalf("second setup repeated the creation line: %q", stdout)
	}
	again, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(again, data) {
		t.Fatalf("second setup changed the file: %v", err)
	}
}

func TestSoh255SetupLeavesExistingValidationUntouched(t *testing.T) {
	t.Run("existing file", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		target := soh255Target(t, root)
		if err := os.WriteFile(target, []byte("mine\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, msg := runSetupWrite(nil, ctx, env, root)
		if code != 0 {
			t.Fatalf("setup code=%d msg=%q", code, msg)
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != "mine\n" {
			t.Fatalf("existing file changed: %q err=%v", data, err)
		}
		if strings.Contains(stdout, "created: "+target) {
			t.Fatalf("setup printed a creation line for an existing file: %q", stdout)
		}
	})
	t.Run("empty file", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		target := soh255Target(t, root)
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, msg := runSetupWrite(nil, ctx, env, root)
		if code != 0 {
			t.Fatalf("setup code=%d msg=%q", code, msg)
		}
		info, err := os.Stat(target)
		if err != nil || info.Size() != 0 {
			t.Fatalf("empty file changed: info=%v err=%v", info, err)
		}
		if strings.Contains(stdout, "created: "+target) {
			t.Fatalf("setup printed a creation line for an empty file: %q", stdout)
		}
	})
	t.Run("directory", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		target := soh255Target(t, root)
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		code, _, msg := runSetupWrite(nil, ctx, env, root)
		if code != 0 {
			t.Fatalf("setup code=%d msg=%q", code, msg)
		}
		info, err := os.Stat(target)
		if err != nil || !info.IsDir() {
			t.Fatalf("directory changed: info=%v err=%v", info, err)
		}
		if !strings.Contains(msg, target) {
			t.Fatalf("warning does not name %s: %q", target, msg)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		real := filepath.Join(root, "real-validation.md")
		if err := os.WriteFile(real, []byte("real\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := soh255Target(t, root)
		if err := os.Symlink(real, target); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatalf("symlink: %v", err)
		}
		code, _, msg := runSetupWrite(nil, ctx, env, root)
		if code != 0 {
			t.Fatalf("setup code=%d msg=%q", code, msg)
		}
		info, err := os.Lstat(target)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("link replaced: info=%v err=%v", info, err)
		}
		data, err := os.ReadFile(real)
		if err != nil || string(data) != "real\n" {
			t.Fatalf("link target changed: %q err=%v", data, err)
		}
		if !strings.Contains(msg, target) {
			t.Fatalf("warning does not name %s: %q", target, msg)
		}
	})
}

func TestSoh255SetupLocalDoesNotCreateValidationFile(t *testing.T) {
	root, env, ctx := setupWriteFixture(t)
	code, stdout, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup --local code=%d msg=%q out=%q", code, msg, stdout)
	}
	if _, err := os.Stat(filepath.Join(root, "VALIDATION.md")); !os.IsNotExist(err) {
		t.Fatalf("setup --local created VALIDATION.md (err=%v)", err)
	}
}

func TestSoh255SetupPlanListsValidationCreation(t *testing.T) {
	root, env, ctx := localPlanFixture(t)
	target := soh255Target(t, root)
	code, stdout, _, msg := runPlanStreams([]string{"--no-hooks"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("plan code=%d msg=%q out=%q", code, msg, stdout)
	}
	if !strings.Contains(stdout, "# would create: "+target) {
		t.Fatalf("plan lacks the creation line for %s: %q", target, stdout)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("plan created VALIDATION.md (err=%v)", err)
	}
}

// F2: the --dry-run preview (not only --plan) lists the VALIDATION.md
// creation line driven by validationWouldCreate, and creates nothing.
// The reviewer's mutant (validationWouldCreate returns false) fails
// the first assertion.
func TestSoh255SetupDryRunListsValidationCreation(t *testing.T) {
	root, env, ctx := setupWriteFixture(t)
	target := soh255Target(t, root)
	code, stdout, msg := runSetupWrite([]string{"--no-hooks", "--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("dry-run code=%d msg=%q out=%q", code, msg, stdout)
	}
	if !strings.Contains(stdout, "# would create: "+target) {
		t.Fatalf("dry-run lacks the would-create line for %s: %q", target, stdout)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("dry-run created VALIDATION.md (err=%v)", err)
	}
	// With the file already there, the dry-run lists no creation.
	if err := os.WriteFile(target, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, msg = runSetupWrite([]string{"--no-hooks", "--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("second dry-run code=%d msg=%q", code, msg)
	}
	if strings.Contains(stdout, "# would create: "+target) {
		t.Fatalf("dry-run would create over an existing VALIDATION.md: %q", stdout)
	}
}

// F3: when the template write fails after the O_EXCL create, the
// partial file this call created is removed, so the "left absent"
// warning is true and the next setup does not keep a truncated copy.
func TestSoh255SetupRemovesPartialValidationOnWriteFailure(t *testing.T) {
	original := validationFileWrite
	t.Cleanup(func() { validationFileWrite = original })
	validationFileWrite = func(f *os.File, data []byte) (int, error) {
		n, _ := f.Write(data[:4])
		return n, errors.New("simulated write failure")
	}
	root, env, ctx := setupWriteFixture(t)
	target := soh255Target(t, root)
	code, _, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup code=%d msg=%q", code, msg)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("partial VALIDATION.md left behind after write failure (err=%v)", err)
	}
	if !strings.Contains(msg, "left absent") {
		t.Fatalf("warning does not claim absence after cleanup: %q", msg)
	}
}
