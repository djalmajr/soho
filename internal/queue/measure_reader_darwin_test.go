//go:build darwin

package queue

import (
	"context"
	"testing"
)

// E8: the slot descriptor never goes to ps.
func TestPsCmdHasNoExtraFiles(t *testing.T) {
	cmd := buildPsCmd(context.Background())
	if cmd.ExtraFiles != nil {
		t.Fatalf("ps ExtraFiles=%v, want nil (fd 3 must not reach ps)", cmd.ExtraFiles)
	}
	if cmd.Stdin != nil {
		t.Fatalf("ps Stdin=%v, want nil (/dev/null)", cmd.Stdin)
	}
	if len(cmd.Args) != 3 || cmd.Args[0] != "/bin/ps" || cmd.Args[2] != "pid=,ppid=,pgid=,rss=,lstart=" {
		t.Fatalf("ps args=%v, want /bin/ps -axo pid=,ppid=,pgid=,rss=,lstart=", cmd.Args)
	}
	if cmd.Env[0] != "LC_ALL=C" {
		t.Fatalf("ps env=%v, want a fixed locale first", cmd.Env)
	}
}

func TestParsePsTable(t *testing.T) {
	entries, err := parsePsTable("  10   1  10  100 Mon Dec 28 00:00:00 2026\n  11  10  10  200 Mon Dec 28 00:00:01 2026\n")
	if err != nil || len(entries) != 2 || entries[0].RSS != 100*1024 || entries[1].PPID != 10 {
		t.Fatalf("entries=%v err=%v, want two rows with KiB converted", entries, err)
	}
	if _, err := parsePsTable("  10   1  10  broken\n"); err == nil {
		t.Fatal("broken ps line accepted, want an error")
	}
	if _, err := parsePsTable("  10   1  10\n"); err == nil {
		t.Fatal("short ps line accepted, want an error")
	}
}
