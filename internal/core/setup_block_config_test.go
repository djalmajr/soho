package core

// G1: setup.block is the instruction-block variant key: known to the config
// entries (config set, session set, setup --set) with the full/short values,
// outside the frozen listing order.

import (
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
