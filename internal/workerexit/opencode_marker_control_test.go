//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenCodeFalseCleanupDirectoryRefused(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	runtime, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Rollback)
	if err := os.Mkdir(filepath.Join(root, opencodeCleanupFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runtime.RequestExit(launch.Terminal, launch.Nonce, runtime.tui.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Wait(context.Background()); err == nil {
		t.Fatal("server cleanup was accepted without an actual completion record")
	}
}
