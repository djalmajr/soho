package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

func noParents(string) string { return "" }

func mkCopyFixture(t *testing.T, dir, name, marker string, size int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "data"), make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	if marker != "" {
		if err := os.WriteFile(path+".soho-origin", []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// oneLowDisk puts every path on a low disk, but the ones under other.
func oneLowDisk(t *testing.T, other string) LowDisks {
	t.Helper()
	old := platform.DiskDevice
	t.Cleanup(func() { platform.DiskDevice = old })
	platform.DiskDevice = func(path string) (string, bool) {
		if other != "" && strings.HasPrefix(path, other) {
			return "other", true
		}
		return "low", true
	}
	return LowDisks{"low": true}
}

func TestCopiesLargestListOrderLimitAndOwners(t *testing.T) {
	low := oneLowDisk(t, "")
	dir := t.TempDir()
	marker := func(i int) string {
		return fmt.Sprintf("project=/p%d/.git\nsource=/p%d\ncreated=x\nworker=w%d\nterminal=t%d\n", i, i, i, i)
	}
	for i := 1; i <= 7; i++ {
		mkCopyFixture(t, dir, fmt.Sprintf("soho-mutation-%d", i), marker(i), i*10)
	}
	registered := mkCopyFixture(t, dir, "by-hand", "", 65)
	now := time.Now()
	rows := []CopyRow{{Path: registered, Owner: "own-worker", Pane: "t90", Source: "/mine", Created: FrictionISO(now.Add(-3 * time.Hour))}}
	copies := CopiesOnLowDisks(low, []string{dir}, rows, "/p7/.git", now)
	parents := func(terminal string) string { return map[string]string{"t7": "t1"}[terminal] }
	lines := LowDiskReport(context.Background(), CopiesDirSize, low, copies, parents, platform.Env{})
	at := func(n int) string { return filepath.Join(dir, fmt.Sprintf("soho-mutation-%d", n)) }
	want := []string{
		largestCopiesHeader,
		"  70 B  " + at(7) + "  this project  age=0m  source=/p7  worker=w7  terminal=t7  parent=t1",
		"  65 B  " + registered + "  this project  age=3h  source=/mine  worker=own-worker  terminal=t90",
		"  60 B  " + at(6) + "  other project  age=0m  source=/p6  worker=w6  terminal=t6",
		"  50 B  " + at(5) + "  other project  age=0m  source=/p5  worker=w5  terminal=t5",
		"  40 B  " + at(4) + "  other project  age=0m  source=/p4  worker=w4  terminal=t4",
		largestCopiesFooter,
	}
	if got := strings.Join(lines, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("list:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

func TestCopiesOnAnotherDiskAndVanishedCopiesStayOut(t *testing.T) {
	low, high := t.TempDir(), t.TempDir()
	disks := oneLowDisk(t, high)
	kept := mkCopyFixture(t, low, "soho-mutation-kept", "", 5)
	gone := mkCopyFixture(t, low, "soho-mutation-gone", "", 50)
	away := mkCopyFixture(t, high, "soho-mutation-away", "", 500)
	awayRow := mkCopyFixture(t, high, "registered", "", 500)
	copies := CopiesOnLowDisks(disks, []string{low, high}, []CopyRow{{Path: awayRow, Owner: "w", Pane: "t1"}}, "", time.Now())
	measure := func(ctx context.Context, path string) (int64, bool) {
		if path == gone {
			if err := os.RemoveAll(gone); err != nil {
				t.Error(err)
			}
		}
		return CopiesDirSize(ctx, path)
	}
	got := strings.Join(LowDiskReport(context.Background(), measure, disks, copies, noParents, platform.Env{}), "\n")
	if !strings.Contains(got, "  5 B  "+kept+"  ") {
		t.Fatalf("the copy of the low disk is missing:\n%s", got)
	}
	for _, path := range []string{gone, away, awayRow} {
		if strings.Contains(got, path) {
			t.Errorf("%s is listed:\n%s", path, got)
		}
	}
}

// Every marker that names no owner gives unknown fields, and none is dropped.
func TestCopiesOwnerUnknownFields(t *testing.T) {
	dir := t.TempDir()
	const head = "project=/p/.git\nsource=/p\ncreated=x\n"
	const unknown = "source=unknown  worker=unknown  terminal=unknown"
	for _, tc := range []struct{ name, marker, want string }{
		{"older-version", head, "source=/p  worker=unknown  terminal=unknown"},
		{"unidentified", head + "worker=-\nterminal=unverified\n", "source=/p  worker=unknown  terminal=unknown"},
		{"no-terminal", head + "worker=w\n", "source=/p  worker=w  terminal=unknown"},
		{"broken", "project=/p/.git\nworker=w\n", unknown},
		{"missing", "", unknown},
		{"worktree-source", "project=/p/.git\nsource=/p/wt\ncreated=x\n", "source=/p/wt  worker=unknown  terminal=unknown  project=/p/.git"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := mkCopyFixture(t, dir, "soho-mutation-"+tc.name, tc.marker, 1)
			if got := ReadCopyOwner(path, nil).Fields(); got != tc.want {
				t.Fatalf("fields = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("link", func(t *testing.T) {
		path := mkCopyFixture(t, dir, "soho-mutation-link", "", 1)
		target := writeMarkerFile(t, head+"worker=w\n")
		if err := os.Symlink(target, path+".soho-origin"); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if got := ReadCopyOwner(path, nil).Fields(); got != unknown {
			t.Fatalf("a linked marker was read: %q", got)
		}
	})
}

func TestCopiesHostileMarkerTextIsEscaped(t *testing.T) {
	low := oneLowDisk(t, "")
	dir := t.TempDir()
	path := mkCopyFixture(t, dir, "soho-mutation-h", "project=/p\x1b]0;x\a\nsource=/s\x1b[2J\rok\ncreated=x\nworker=w\u202eevil\nterminal=t\x9b1\t2\n", 1)
	copies := CopiesOnLowDisks(low, []string{dir}, nil, "", time.Now())
	got := strings.Join(LowDiskReport(context.Background(), CopiesDirSize, low, copies, noParents, platform.Env{}), "\n")
	for _, r := range got {
		if r != '\n' && (r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == 0x202e) {
			t.Fatalf("character %U reached the output: %q", r, got)
		}
	}
	if !utf8.ValidString(got) {
		t.Fatalf("raw bytes reached the output: %q", got)
	}
	for _, want := range []string{path, `source=/s\x1b[2J\rok`, `worker=w\u202eevil`} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q is missing: %q", want, got)
		}
	}
}

type listingFake struct {
	transport.Transport
	calls int
	reply transport.Reply[[]transport.Terminal]
}

func (f *listingFake) List(_ context.Context, scope transport.Scope, _ transport.Call) transport.Reply[[]transport.Terminal] {
	f.calls++
	return f.reply
}

func TestCopiesParentsComeFromOneListing(t *testing.T) {
	hc := platform.Env{"SOHO_TRANSPORT": "hc"}
	live := transport.Reply[[]transport.Terminal]{Valid: true, Value: []transport.Terminal{
		{PaneID: "t2", Parent: "t1", ParentKnown: true}, {PaneID: "t3", Parent: "x", ParentKnown: false}}}
	fake := &listingFake{reply: live}
	parents := CopyParents(hc, transport.Services{Runtime: fake})
	if got := []string{parents("t2"), parents("t3"), parents("t-gone"), parents("")}; strings.Join(got, ",") != "t1,,," || fake.calls != 1 {
		t.Fatalf("parents=%q calls=%d; want t1 only, from one listing", got, fake.calls)
	}
	failed := &listingFake{reply: transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Cause: errors.New("down")}}}
	parents = CopyParents(hc, transport.Services{Runtime: failed})
	if parents("t2") != "" || parents("t2") != "" || failed.calls != 1 {
		t.Fatalf("a failed listing gave a parent, or was read %d times", failed.calls)
	}
	legacy := &listingFake{reply: live}
	if CopyParents(platform.Env{}, transport.Services{Runtime: legacy})("t2") != "" || legacy.calls != 0 {
		t.Fatal("the legacy transport was listed")
	}
}

// The walk ends with its time although the measured folder does not: a read
// that never returns cannot hold the command.
func TestCopiesSizeStopsAtTheDeadline(t *testing.T) {
	old := walkCopy
	entered, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	walkCopy = func(_ context.Context, _ string, total *atomic.Int64) bool {
		defer close(ended)
		total.Add(10)
		close(entered)
		<-release
		return true
	}
	t.Cleanup(func() { close(release); <-ended; walkCopy = old })
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-entered; cancel() }()
	done := make(chan CopySize, 1)
	go func() {
		bytes, whole := CopiesDirSize(ctx, t.TempDir())
		done <- CopySize{Bytes: bytes, Partial: !whole}
	}()
	select {
	case size := <-done:
		if size.String() != "at least 10 B" {
			t.Fatalf("an interrupted walk gave %q", size)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the measure did not end with its deadline")
	}
}

func TestCopiesThousandsAfterTheDeadlineAreAllPartial(t *testing.T) {
	low := oneLowDisk(t, "")
	copies := make([]ListedCopy, 3000)
	dir := t.TempDir()
	for i := range copies {
		copies[i] = ListedCopy{Path: dir}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := strings.Join(LowDiskReport(ctx, CopiesDirSize, low, copies, noParents, platform.Env{}), "\n")
	if strings.Count(got, "size unknown") != LargestCopiesShown || !strings.Contains(got, "3000 of 3000 sizes are partial") || strings.Contains(got, "0 B") {
		t.Fatalf("unexpected list:\n%s", got)
	}
}

func TestCopiesUnreadableFolderIsPartial(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod fixture requires Unix permissions")
	}
	path := mkCopyFixture(t, t.TempDir(), "c", "", 7)
	closed := filepath.Join(path, "closed")
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("fixture is readable with current privileges")
	}
	bytes, whole := CopiesDirSize(context.Background(), path)
	if text := (CopySize{Bytes: bytes, Partial: !whole}).String(); text != "at least 7 B" {
		t.Fatalf("size = %q, want at least 7 B", text)
	}
}

func TestCopiesGoCacheLine(t *testing.T) {
	low := oneLowDisk(t, "/elsewhere")
	size := func(bytes int64, whole bool) func(context.Context, string) (int64, bool) {
		return func(context.Context, string) (int64, bool) { return bytes, whole }
	}
	const limit = int64(10) << 30
	for _, tc := range []struct {
		name, cache string
		bytes       int64
		whole       bool
		want        string
	}{
		{"at-the-limit", "/cache", limit, true, ""},
		{"over", "/cache", limit + 1, true, "Go build cache: 10.0 GB in /cache; 'go clean -cache' empties it for every project (soho never runs it)"},
		{"partial-over", "/cache", 2 * limit, false, "Go build cache: at least 20.0 GB in /cache; 'go clean -cache' empties it for every project (soho never runs it)"},
		{"partial-under", "/cache", limit - 1, false, ""},
		{"other-disk", "/elsewhere/cache", 2 * limit, true, ""},
		{"off", "off", 2 * limit, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(LowDiskReport(context.Background(), size(tc.bytes, tc.whole), low, nil, noParents, platform.Env{"GOCACHE": tc.cache}), "\n")
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCopiesGoCacheDefaultFolder(t *testing.T) {
	home := t.TempDir()
	env, want := platform.Env{"HOME": home}, filepath.Join(home, ".cache", "go-build")
	switch runtime.GOOS {
	case "darwin":
		want = filepath.Join(home, "Library", "Caches", "go-build")
	case "windows":
		env, want = platform.Env{"LocalAppData": home}, filepath.Join(home, "go-build")
	}
	if got := GoCacheDir(env); got != want {
		t.Fatalf("folder = %q, want %q", got, want)
	}
	if got := GoCacheDir(platform.Env{}); got != "" {
		t.Fatalf("folder without a home = %q", got)
	}
}

func TestCopiesWarnMBConfigKey(t *testing.T) {
	if !ConfigKeyOk("copy_warn_mb") {
		t.Fatal("copy_warn_mb is not a known key")
	}
	for value, ok := range map[string]bool{"0": true, "5120": true, "8796093022207": true, "8796093022208": false, "-1": false, "1.5": false, "": false, "5GB": false, "99999999999999999999": false} {
		if got := ConfigValueOk("copy_warn_mb", value, platform.Env{}, ""); got != ok {
			t.Errorf("value %q: ok=%t, want %t", value, got, ok)
		}
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "config.defaults"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "\ncopy_warn_mb=5120\n") != 1 {
		t.Fatal("config.defaults does not carry copy_warn_mb=5120 once")
	}
}

func TestCopiesReleaseCommandQuotes(t *testing.T) {
	for path, want := range map[string]string{
		"/tmp/soho-mutation-1": "soho copies release /tmp/soho-mutation-1",
		"/tmp/a b":             "soho copies release '/tmp/a b'",
		"/tmp/a'$(x)":          `soho copies release '/tmp/a'\''$(x)'`,
	} {
		if got := CopyReleaseCommand(path); got != want {
			t.Errorf("command = %q, want %q", got, want)
		}
	}
}
