package core

// G1: setup.block is the instruction-block variant key: known to the config
// entries (config set, session set, setup --set) with the full/short values,
// outside the frozen listing order.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestSetupBlockKeyAcceptsFullShortOnly(t *testing.T) {
	if !ConfigKeyOk("setup.block") {
		t.Fatal("setup.block is not a known configuration key")
	}
	for _, value := range []string{"full", "short"} {
		if !ConfigValueOk("setup.block", value, platform.Env{}, "") {
			t.Fatalf("setup.block=%q must be accepted", value)
		}
	}
	for _, value := range []string{"", "FULL", "Short", "yes", "true", "1", "full short", "block", " full", "full#x"} {
		if ConfigValueOk("setup.block", value, platform.Env{}, "") {
			t.Fatalf("setup.block=%q must be refused", value)
		}
	}
	// The normalized spelling is the reader's (the loader stores setup.block
	// as setup_block); the entry keys stay the file spelling.
	if NormalizeKey("setup.block") != "setup_block" {
		t.Fatalf("NormalizeKey(setup.block) = %q, want setup_block", NormalizeKey("setup.block"))
	}
}

func TestSetupBlockDefaultIsFullInTheBundledDefaults(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "config.defaults"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "setup.block=") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || lines[0] != "setup.block=full" {
		t.Fatalf("bundled defaults carry %v, want exactly setup.block=full", lines)
	}
}

// TestSetupBlockConsumersRefuseAnInvalidValue: the config set and session
// set consumers refuse an invalid setup.block with exit 2 and leave their
// configuration file byte for byte intact (review F3): the value validation
// runs before any directory, lock or file write, so a refused value never
// reaches a layer — the consumer stays tied to ConfigValueOk, not only the
// validator itself.
func TestSetupBlockConsumersRefuseAnInvalidValue(t *testing.T) {
	ctx, env, cwd, conf := footprintConfigSetFixture(t)
	if err := os.WriteFile(conf, []byte("setup.block=full\nmax_workers=5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionFile := SessionConfPath(ctx, env, cwd)
	if sessionFile == "" {
		t.Fatal("the fixture has no session layer")
	}
	if err := os.MkdirAll(filepath.Dir(sessionFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionFile, []byte("setup.block=full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		name string
		fn   func()
		file string
	}{
		{"config set", func() { CmdConfigSet([]string{"setup.block", "bogus"}, ctx, env, cwd) }, conf},
		{"session set", func() { CmdSessionSet([]string{"setup.block", "bogus"}, ctx, env, cwd) }, sessionFile},
	} {
		t.Run(call.name, func(t *testing.T) {
			before, err := os.ReadFile(call.file)
			if err != nil {
				t.Fatal(err)
			}
			code, message := 0, ""
			func() {
				defer func() {
					if v := recover(); v != nil {
						e, ok := v.(*platform.ExitError)
						if !ok {
							panic(v)
						}
						code, message = e.Code, e.Msg
					}
				}()
				call.fn()
			}()
			after, err := os.ReadFile(call.file)
			if err != nil {
				t.Fatal(err)
			}
			if code != 2 {
				t.Fatalf("code=%d message=%q, want exit 2", code, message)
			}
			for _, want := range []string{"setup.block", "bogus", "invalid value"} {
				if !strings.Contains(message, want) {
					t.Fatalf("message %q lacks %q", message, want)
				}
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("the refused set changed %s: %q -> %q", call.file, before, after)
			}
		})
	}
}
