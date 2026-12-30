package gocacheprog

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func hashOf(data []byte) []byte { h := sha256.Sum256(data); return h[:] }

func seedEntry(t *testing.T, dir string, action, output []byte, body []byte) (aPath, dPath string) {
	t.Helper()
	idHex := hex.EncodeToString(action)
	aPath, _ = entryPaths(dir, idHex)
	_, dPath = entryPaths(dir, hex.EncodeToString(output))
	if err := os.MkdirAll(filepath.Dir(dPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(aPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("v1 %x %x %20d %20d\n", action, output, len(body), time.Now().UnixNano())
	if err := os.WriteFile(aPath, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	return aPath, dPath
}

type clientResp struct {
	ID            int64    `json:"ID"`
	Err           string   `json:"Err"`
	KnownCommands []string `json:"KnownCommands"`
	Miss          bool     `json:"Miss"`
	OutputID      []byte   `json:"OutputID"`
	Size          int64    `json:"Size"`
	DiskPath      string   `json:"DiskPath"`
}

func runProg(t *testing.T, private, shared string, input []byte) (int, []clientResp) {
	t.Helper()
	var out bytes.Buffer
	code := Run(bytes.NewReader(input), &out, &bytes.Buffer{}, private, shared)
	var resps []clientResp
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 1024*1024), 64*1024*1024)
	for sc.Scan() {
		if len(strings.TrimSpace(sc.Text())) == 0 {
			continue
		}
		var r clientResp
		if err := json.Unmarshal([]byte(sc.Text()), &r); err != nil {
			t.Fatalf("bad response line %q: %v", sc.Text(), err)
		}
		resps = append(resps, r)
	}
	return code, resps
}

func reqLine(t *testing.T, id int64, cmd string, action, output []byte, size int64) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"ID": id, "Command": cmd, "ActionID": action, "OutputID": output, "BodySize": size})
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func bodyLine(body []byte) []byte {
	return []byte(`"` + base64.StdEncoding.EncodeToString(body) + "\"\n")
}

func TestGocacheprogHandshakeAndMiss(t *testing.T) {
	dir := t.TempDir()
	priv, shared := filepath.Join(dir, "priv"), filepath.Join(dir, "shared")
	code, resps := runProg(t, priv, shared, []byte("\n"+string(reqLine(t, 1, "get", hashOf([]byte("a")), nil, 0))+"\n"+string(reqLine(t, 2, "close", nil, nil, 0))))
	if code != 0 || len(resps) != 3 {
		t.Fatalf("code=%d resps=%+v", code, resps)
	}
	if resps[0].ID != 0 || fmt.Sprint(resps[0].KnownCommands) != "[get put close]" {
		t.Fatalf("announcement: %+v", resps[0])
	}
	if !resps[1].Miss || resps[1].ID != 1 {
		t.Fatalf("get miss: %+v", resps[1])
	}
	if resps[2].ID != 2 || resps[2].Err != "" {
		t.Fatalf("close: %+v", resps[2])
	}
}

func TestGocacheprogPutThenGetPrivate(t *testing.T) {
	dir := t.TempDir()
	priv, shared := filepath.Join(dir, "priv"), filepath.Join(dir, "shared")
	body := []byte("hello cache body")
	action, output := hashOf([]byte("action-1")), hashOf(body)
	var in bytes.Buffer
	in.Write(reqLine(t, 1, "put", action, output, int64(len(body))))
	in.Write(bodyLine(body))
	in.Write(reqLine(t, 2, "get", action, nil, 0))
	in.Write(reqLine(t, 3, "close", nil, nil, 0))
	code, resps := runProg(t, priv, shared, in.Bytes())
	if code != 0 || len(resps) != 4 {
		t.Fatalf("code=%d resps=%+v", code, resps)
	}
	put := resps[1]
	if put.Err != "" || put.DiskPath == "" || put.Size != int64(len(body)) {
		t.Fatalf("put: %+v", put)
	}
	got, err := os.ReadFile(put.DiskPath)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("disk path body: %q err=%v", got, err)
	}
	hit := resps[2]
	if hit.Miss || hit.DiskPath != put.DiskPath || !bytes.Equal(hit.OutputID, output) || hit.Size != int64(len(body)) {
		t.Fatalf("get after put: %+v", hit)
	}
	// The shared layer stays empty and the put never wrote there.
	if _, err := os.Stat(shared); !os.IsNotExist(err) {
		t.Fatalf("shared dir created by put: err=%v", err)
	}
	// A plain go layout: the -a file under the action hash parses.
	if _, err := os.Stat(filepath.Join(priv, hex.EncodeToString(action)[:2], hex.EncodeToString(action)+"-a")); err != nil {
		t.Fatalf("index file missing: %v", err)
	}
}

func TestGocacheprogGetSharedReadOnly(t *testing.T) {
	dir := t.TempDir()
	priv, shared := filepath.Join(dir, "priv"), filepath.Join(dir, "shared")
	body := []byte("shared body")
	action, output := hashOf([]byte("shared-action")), hashOf(body)
	_, dPath := seedEntry(t, shared, action, output, body)
	before, _ := os.Stat(dPath)
	listShared := func() []string {
		var files []string
		_ = filepath.WalkDir(shared, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, p)
			}
			return nil
		})
		return files
	}
	filesBefore := listShared()
	code, resps := runProg(t, priv, shared, append(reqLine(t, 7, "get", action, nil, 0), reqLine(t, 8, "close", nil, nil, 0)...))
	if code != 0 || len(resps) != 3 {
		t.Fatalf("code=%d resps=%+v", code, resps)
	}
	hit := resps[1]
	if hit.Miss || hit.DiskPath != dPath || !bytes.Equal(hit.OutputID, output) {
		t.Fatalf("shared hit: %+v want DiskPath %s", hit, dPath)
	}
	after, _ := os.Stat(dPath)
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Fatalf("shared body touched: before=%v after=%v", before, after)
	}
	// No new files appeared in the shared layer.
	if filesAfter := listShared(); fmt.Sprint(filesAfter) != fmt.Sprint(filesBefore) {
		t.Fatalf("shared files changed: before=%v after=%v", filesBefore, filesAfter)
	}
}

func TestGocacheprogSharedDamageIsMiss(t *testing.T) {
	body := []byte("damage body")
	action, output := hashOf([]byte("damage-action")), hashOf(body)
	cases := []struct {
		name string
		mut  func(t *testing.T, shared string, aPath, dPath string)
	}{
		{"wrong length", func(t *testing.T, _ string, a, _ string) {
			raw, _ := os.ReadFile(a)
			_ = os.WriteFile(a, append(raw, 'x'), 0o644)
		}},
		{"wrong version", func(t *testing.T, _ string, a, _ string) {
			raw, _ := os.ReadFile(a)
			raw[1] = '2'
			_ = os.WriteFile(a, raw, 0o644)
		}},
		{"body missing", func(t *testing.T, _ string, _, d string) { _ = os.Remove(d) }},
		{"body is a directory", func(t *testing.T, _ string, _, d string) {
			_ = os.Remove(d)
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"body size disagrees", func(t *testing.T, _ string, _, d string) {
			_ = os.WriteFile(d, []byte("short"), 0o644)
		}},
		{"body is a link", func(t *testing.T, _ string, _, d string) {
			real := filepath.Join(filepath.Dir(d), "real")
			_ = os.WriteFile(real, body, 0o644)
			_ = os.Remove(d)
			if err := os.Symlink(real, d); err != nil {
				t.Fatal(err)
			}
		}},
		{"entry unreadable", func(t *testing.T, _ string, a, _ string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads files regardless of mode")
			}
			if runtime.GOOS == "windows" {
				t.Skip("a mode of 0 does not take the read permission away on Windows")
			}
			if err := os.Chmod(a, 0); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shared := filepath.Join(t.TempDir(), "shared")
			aPath, dPath := seedEntry(t, shared, action, output, body)
			tc.mut(t, shared, aPath, dPath)
			_, resps := runProg(t, filepath.Join(t.TempDir(), "priv"), shared, append(reqLine(t, 1, "get", action, nil, 0), reqLine(t, 2, "close", nil, nil, 0)...))
			if len(resps) != 3 || !resps[1].Miss || resps[1].Err != "" {
				t.Fatalf("resps=%+v want a miss", resps)
			}
		})
	}
}

func TestGocacheprogPutBodyVariants(t *testing.T) {
	t.Run("zero bytes", func(t *testing.T) {
		dir := t.TempDir()
		action, output := hashOf([]byte("zero")), hashOf(nil)
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", action, output, 0))
		in.Write(reqLine(t, 2, "get", action, nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 3 || resps[1].Err != "" || resps[1].Size != 0 {
			t.Fatalf("put zero: %+v", resps)
		}
		if resps[2].Miss || resps[2].Size != 0 {
			t.Fatalf("get zero: %+v", resps[2])
		}
	})
	t.Run("larger than the read buffer", func(t *testing.T) {
		dir := t.TempDir()
		body := bytes.Repeat([]byte("0123456789abcdef"), 20000) // 320 KiB
		action, output := hashOf([]byte("big")), hashOf(body)
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", action, output, int64(len(body))))
		in.Write(bodyLine(body))
		in.Write(reqLine(t, 2, "get", action, nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 3 || resps[1].Err != "" {
			t.Fatalf("put big: %+v", resps)
		}
		got, err := os.ReadFile(resps[1].DiskPath)
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("big body round trip: len=%d err=%v", len(got), err)
		}
		if resps[2].Miss {
			t.Fatalf("get big: %+v", resps[2])
		}
	})
	t.Run("wrong size", func(t *testing.T) {
		dir := t.TempDir()
		body := []byte("abc")
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", hashOf([]byte("ws")), hashOf(body), 99))
		in.Write(bodyLine(body))
		in.Write(reqLine(t, 2, "close", nil, nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 3 || resps[1].Err == "" {
			t.Fatalf("want Err for wrong size: %+v", resps)
		}
		// No entry or temp file was left behind in the private layer.
		var left []string
		_ = filepath.WalkDir(filepath.Join(dir, "priv"), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				left = append(left, p)
			}
			return nil
		})
		if len(left) != 0 {
			t.Fatalf("failed put left files: %v", left)
		}
	})
	t.Run("base64 cut in the middle", func(t *testing.T) {
		dir := t.TempDir()
		enc := base64.StdEncoding.EncodeToString([]byte("cut off body"))
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", hashOf([]byte("cut")), hashOf([]byte("cut off body")), 13))
		in.Write([]byte(`"` + enc[:len(enc)-4] + "\"\n"))
		in.Write(reqLine(t, 2, "close", nil, nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 3 || resps[1].Err == "" {
			t.Fatalf("want Err for cut base64: %+v", resps)
		}
	})
	t.Run("non-JSON line and unknown command keep serving", func(t *testing.T) {
		dir := t.TempDir()
		var in bytes.Buffer
		in.WriteString("this is not json\n")
		in.Write(reqLine(t, 5, "frobnicate", nil, nil, 0))
		in.Write(reqLine(t, 6, "get", hashOf([]byte("x")), nil, 0))
		in.Write(reqLine(t, 6, "close", nil, nil, 0)) // duplicate ID: answered in order
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 4 {
			t.Fatalf("resps=%+v", resps)
		}
		if resps[1].ID != 5 || resps[1].Err == "" {
			t.Fatalf("unknown command: %+v", resps[1])
		}
		if !resps[2].Miss || resps[2].ID != 6 {
			t.Fatalf("get after bad lines: %+v", resps[2])
		}
		if resps[3].ID != 6 || resps[3].Err != "" {
			t.Fatalf("close with duplicate ID: %+v", resps[3])
		}
	})
}

func TestGocacheprogSharedEqualsPrivate(t *testing.T) {
	dir := t.TempDir()
	same := filepath.Join(dir, "cache")
	body := []byte("same dir")
	var in bytes.Buffer
	in.Write(reqLine(t, 1, "put", hashOf([]byte("same")), hashOf(body), int64(len(body))))
	in.Write(bodyLine(body))
	in.Write(reqLine(t, 2, "get", hashOf([]byte("same")), nil, 0))
	_, resps := runProg(t, same, same, in.Bytes())
	if len(resps) != 3 || resps[1].Err != "" || resps[2].Miss {
		t.Fatalf("resps=%+v", resps)
	}
}

// TestGocacheprogHelper re-runs this test binary as the GOCACHEPROG child
// for the go integration test; without the helper env it is a no-op pass.
func TestGocacheprogHelper(t *testing.T) {
	priv := os.Getenv("GOCACHEPROG_HELPER_PRIVATE")
	if priv == "" {
		return
	}
	os.Exit(Run(os.Stdin, os.Stdout, os.Stderr, priv, os.Getenv("GOCACHEPROG_HELPER_SHARED")))
}

func TestGocacheprogGoBuildReusesSharedAndWritesPrivateOnly(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not in PATH")
	}
	if runtime.GOOS == "windows" {
		t.Skip("go build cache integration runs on unix in this slice")
	}
	dir := t.TempDir()
	mod := filepath.Join(dir, "mod")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/tiny\n\ngo 1.25\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mod, "main.go"), []byte("package main\n\nfunc main() { println(\"tiny\") }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mod, "main_test.go"), []byte("package main\n\nimport \"testing\"\n\nfunc TestTiny(t *testing.T) {}\n"), 0o644)
	shared, priv := filepath.Join(dir, "shared"), filepath.Join(dir, "priv")
	runGo := func(args ...string) (string, error) {
		cmd := exec.Command(goBin, args...)
		cmd.Dir = mod
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + filepath.Join(dir, "home"),
			"GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local",
			"GOCACHE=" + shared,
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := runGo("build", "-o", filepath.Join(dir, "tiny1"), "."); err != nil {
		t.Fatalf("warm shared build: %v\n%s", err, out)
	}
	snapshot := func(root string) map[string]int64 {
		m := map[string]int64{}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				m[p] = info.Size()
			}
			return nil
		})
		return m
	}
	before := snapshot(shared)
	// Build through the program: shared read-only, private writes.
	cmd := exec.Command(goBin, "build", "-o", filepath.Join(dir, "tiny2"), ".")
	cmd.Dir = mod
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(dir, "home"),
		"GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local",
		"GOCACHE=" + priv,
		"GOCACHEPROG=" + os.Args[0] + ` -test.run=^TestGocacheprogHelper$ -test.count=1`,
		"GOCACHEPROG_HELPER_PRIVATE=" + priv,
		"GOCACHEPROG_HELPER_SHARED=" + shared,
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("prog build: %v\n%s", err, out)
	}
	after := snapshot(shared)
	if len(before) != len(after) {
		t.Fatalf("shared file count changed: %d -> %d", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("shared file %s size changed %d -> %d", k, v, after[k])
		}
	}
	if _, err := os.Stat(filepath.Join(priv)); err != nil {
		t.Fatalf("private cache not created: %v", err)
	}
	privFiles := 0
	_ = filepath.WalkDir(priv, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			privFiles++
		}
		return nil
	})
	if privFiles == 0 {
		t.Fatal("private cache is empty after the prog build")
	}
	// Test caching through the program works, twice.
	for i := 0; i < 2; i++ {
		cmd := exec.Command(goBin, "test", "-count=1", ".")
		cmd.Dir = mod
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + filepath.Join(dir, "home"),
			"GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local",
			"GOCACHE=" + priv,
			"GOCACHEPROG=" + os.Args[0] + ` -test.run=^TestGocacheprogHelper$ -test.count=1`,
			"GOCACHEPROG_HELPER_PRIVATE=" + priv,
			"GOCACHEPROG_HELPER_SHARED=" + shared,
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("prog go test %d: %v\n%s", i, out, err)
		}
	}
}

func TestGocacheprogBodyLineVariants(t *testing.T) {
	t.Run("quote and more text after it", func(t *testing.T) {
		dir := t.TempDir()
		body := []byte("payload with trailing junk")
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", hashOf([]byte("qjunk")), hashOf(body), int64(len(body))))
		in.Write([]byte(`"` + base64.StdEncoding.EncodeToString(body) + `" trailing junk here` + "\n"))
		in.Write(reqLine(t, 2, "get", hashOf([]byte("qjunk")), nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 3 || resps[1].Err != "" || resps[2].Miss {
			t.Fatalf("resps=%+v", resps)
		}
	})
	t.Run("text after the quote longer than the reader", func(t *testing.T) {
		dir := t.TempDir()
		body := []byte("payload with a long tail")
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", hashOf([]byte("qlong")), hashOf(body), int64(len(body))))
		in.Write([]byte(`"` + base64.StdEncoding.EncodeToString(body) + `"` + strings.Repeat("x", 200*1024) + "\n"))
		in.Write(reqLine(t, 2, "get", hashOf([]byte("qlong")), nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 3 || resps[1].Err != "" || resps[2].Miss {
			t.Fatalf("resps=%+v", resps)
		}
	})
	t.Run("empty line before the body", func(t *testing.T) {
		dir := t.TempDir()
		body := []byte("after blank lines")
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", hashOf([]byte("blank")), hashOf(body), int64(len(body))))
		in.WriteString("\n\n")
		in.Write(bodyLine(body))
		in.Write(reqLine(t, 2, "get", hashOf([]byte("blank")), nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 3 || resps[1].Err != "" || resps[2].Miss {
			t.Fatalf("resps=%+v", resps)
		}
	})
	t.Run("no closing quote leaves the next request intact", func(t *testing.T) {
		dir := t.TempDir()
		body := []byte("truncated body")
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", hashOf([]byte("trunc")), hashOf(body), int64(len(body))))
		// Truncated line: opening quote, base64, no closing quote.
		in.WriteString(`"` + base64.StdEncoding.EncodeToString(body) + "\n")
		in.Write(reqLine(t, 2, "get", hashOf([]byte("anything")), nil, 0))
		in.Write(reqLine(t, 3, "close", nil, nil, 0))
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 4 {
			t.Fatalf("resps=%+v want announcement, Err, get miss, close", resps)
		}
		if resps[1].Err == "" {
			t.Fatalf("truncated body must answer Err: %+v", resps[1])
		}
		if !resps[2].Miss || resps[2].ID != 2 {
			t.Fatalf("next get lost: %+v", resps[2])
		}
		if resps[3].ID != 3 || resps[3].Err != "" {
			t.Fatalf("close: %+v", resps[3])
		}
	})
	t.Run("end of input in the middle of the body", func(t *testing.T) {
		dir := t.TempDir()
		body := []byte("cut by EOF")
		var in bytes.Buffer
		in.Write(reqLine(t, 1, "put", hashOf([]byte("eof")), hashOf(body), int64(len(body))))
		in.WriteString(`"` + base64.StdEncoding.EncodeToString(body)[:8])
		_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
		if len(resps) != 2 || resps[1].Err == "" {
			t.Fatalf("EOF mid-body must answer Err: %+v", resps)
		}
	})
}

func TestGocacheprogBodyChunkBoundaries(t *testing.T) {
	// The reader buffer is 64 KiB, so encoded lengths of 65536 bytes
	// (decoded 49152) straddle a part; test one byte around it.
	for _, size := range []int{49151, 49152, 49153} {
		t.Run(fmt.Sprintf("decoded %d bytes", size), func(t *testing.T) {
			dir := t.TempDir()
			body := bytes.Repeat([]byte("0123456789abcdef"), size/16+1)[:size]
			var in bytes.Buffer
			in.Write(reqLine(t, 1, "put", hashOf([]byte("boundary")), hashOf(body), int64(size)))
			in.Write(bodyLine(body))
			in.Write(reqLine(t, 2, "get", hashOf([]byte("boundary")), nil, 0))
			_, resps := runProg(t, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"), in.Bytes())
			if len(resps) != 3 || resps[1].Err != "" || resps[2].Miss {
				t.Fatalf("size %d: resps=%+v", size, resps)
			}
			got, err := os.ReadFile(resps[1].DiskPath)
			if err != nil || !bytes.Equal(got, body) {
				t.Fatalf("size %d: round trip len=%d err=%v", size, len(got), err)
			}
		})
	}
}

func TestGocacheprogPrivateSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	priv := filepath.Join(dir, "priv")
	if err := os.Symlink(outside, priv); err != nil {
		t.Fatal(err)
	}
	body := []byte("must not escape")
	var in bytes.Buffer
	in.Write(reqLine(t, 1, "put", hashOf([]byte("link")), hashOf(body), int64(len(body))))
	in.Write(bodyLine(body))
	var out, errBuf bytes.Buffer
	code := Run(&in, &out, &errBuf, priv, filepath.Join(dir, "shared"))
	if code != 1 {
		t.Fatalf("code=%d want 1 for a symlinked private folder", code)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("wrote through the link: %v", entries)
	}
}

func TestGocacheprogPutMemoryBounded(t *testing.T) {
	allocFor := func(size int) uint64 {
		dir := t.TempDir()
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		var out bytes.Buffer
		_ = Run(&streamingBodyInput{size: size}, &out, &bytes.Buffer{}, filepath.Join(dir, "priv"), filepath.Join(dir, "shared"))
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	small := allocFor(1024)
	big := allocFor(64 * 1024 * 1024)
	if int64(big)-int64(small) > 8*1024*1024 {
		t.Fatalf("64 MiB put allocated %d bytes more than a small put (limit 8 MiB)", int64(big)-int64(small))
	}
}

// streamingBodyInput generates a put request, a base64 body line and a
// close request in fixed-size chunks, never materializing the body.
type streamingBodyInput struct {
	size    int
	stage   int // 0 request, 1 body, 2 close, 3 done
	pending []byte
	pos     int
	done    int // decoded bytes already produced
	opened  bool
	scratch [16384]byte // reused encoded chunk; Read copies it out
	raw     [12288]byte // reused decoded chunk
}

func (s *streamingBodyInput) Read(p []byte) (int, error) {
	for s.pos >= len(s.pending) {
		if !s.fill() {
			return 0, io.EOF
		}
		s.pos = 0
	}
	n := copy(p, s.pending[s.pos:])
	s.pos += n
	return n, nil
}

func (s *streamingBodyInput) fill() bool {
	switch s.stage {
	case 0:
		req, _ := json.Marshal(map[string]any{"ID": int64(1), "Command": "put", "ActionID": hashOf([]byte("mem")), "OutputID": hashOf([]byte("mem-out")), "BodySize": int64(s.size)})
		s.pending = append(append([]byte{}, req...), '\n')
		s.stage = 1
		return true
	case 1:
		if !s.opened {
			s.opened = true
			s.pending = []byte(`"`)
			return true
		}
		if s.done >= s.size {
			s.pending = []byte(`"` + "\n")
			s.stage = 2
			return true
		}
		chunk := s.size - s.done
		if chunk > 12288 {
			chunk = 12288
		}
		for i := range s.raw[:chunk] {
			s.raw[i] = byte('0' + i%10)
		}
		base64.StdEncoding.Encode(s.scratch[:], s.raw[:chunk])
		s.pending = s.scratch[:base64.StdEncoding.EncodedLen(chunk)]
		s.done += chunk
		return true
	case 2:
		s.pending = []byte(`{"ID":2,"Command":"close"}` + "\n")
		s.stage = 3
		return true
	default:
		return false
	}
}
