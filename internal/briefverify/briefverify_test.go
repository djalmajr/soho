package briefverify

// SOH-587 (stage a): the Verify: line parser. One table per rule the brief
// names — ok, exit 3, text, the ASCII '->' separator, the last arrow when the
// command holds one, fenced lines ignored, every malformed reason, the line
// numbers — plus the IsUnfilteredSuite cases.

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		verifies  []Verify
		malformed []Malformed
	}{
		{
			name:     "empty body",
			body:     "",
			verifies: nil, malformed: nil,
		},
		{
			name:     "ok is exit 0",
			body:     "Verify: go test ./internal/briefverify/ → ok",
			verifies: []Verify{{Line: 1, Command: "go test ./internal/briefverify/", Expect: "exit", ExitCode: 0}},
		},
		{
			name:     "exit 3",
			body:     "Verify: false → exit 3",
			verifies: []Verify{{Line: 1, Command: "false", Expect: "exit", ExitCode: 3}},
		},
		{
			name: "exit boundaries 0 and 255",
			body: "Verify: true → exit 0\nVerify: true → exit 255",
			verifies: []Verify{
				{Line: 1, Command: "true", Expect: "exit", ExitCode: 0},
				{Line: 2, Command: "true", Expect: "exit", ExitCode: 255},
			},
		},
		{
			name:     "other expected result is text",
			body:     "Verify: echo hi → hi",
			verifies: []Verify{{Line: 1, Command: "echo hi", Expect: "text", Text: "hi"}},
		},
		{
			name:     "ASCII arrow separator",
			body:     "Verify: go vet ./internal/dispatch/ -> ok",
			verifies: []Verify{{Line: 1, Command: "go vet ./internal/dispatch/", Expect: "exit", ExitCode: 0}},
		},
		{
			name:     "the last arrow splits when the command holds one",
			body:     "Verify: grep 'a -> b' file -> ok",
			verifies: []Verify{{Line: 1, Command: "grep 'a -> b' file", Expect: "exit", ExitCode: 0}},
		},
		{
			name:     "fenced lines are ignored, after the fence the line counts",
			body:     "```text\nVerify: echo inside → ok\n```\nVerify: echo outside → ok",
			verifies: []Verify{{Line: 4, Command: "echo outside", Expect: "exit", ExitCode: 0}},
		},
		{
			name:     "tilde fence ignores the line too",
			body:     "~~~\nVerify: echo inside → ok\n~~~\n",
			verifies: nil, malformed: nil,
		},
		{
			name:      "missing separator",
			body:      "Verify: echo ok",
			malformed: []Malformed{{Line: 1, Reason: "missing the → <expected> part"}},
		},
		{
			name:      "empty command",
			body:      "Verify: → ok",
			malformed: []Malformed{{Line: 1, Reason: "empty command"}},
		},
		{
			name:      "empty expected result",
			body:      "Verify: echo → ",
			malformed: []Malformed{{Line: 1, Reason: "empty expected result"}},
		},
		{
			name:      "exit above 255 is malformed",
			body:      "Verify: echo → exit 256",
			malformed: []Malformed{{Line: 1, Reason: "exit expects an integer from 0 to 255"}},
		},
		{
			name:      "exit with a non-number is malformed",
			body:      "Verify: echo → exit abc",
			malformed: []Malformed{{Line: 1, Reason: "exit expects an integer from 0 to 255"}},
		},
		{
			name:      "exit below 0 is malformed",
			body:      "Verify: echo → exit -1",
			malformed: []Malformed{{Line: 1, Reason: "exit expects an integer from 0 to 255"}},
		},
		{
			name: "line numbers count from 1 across the body",
			body: "# Goal\nDo it.\n\nVerify: echo a → ok\nVerify: broken\n\nVerify: echo b → exit 3",
			verifies: []Verify{
				{Line: 4, Command: "echo a", Expect: "exit", ExitCode: 0},
				{Line: 7, Command: "echo b", Expect: "exit", ExitCode: 3},
			},
			malformed: []Malformed{{Line: 5, Reason: "missing the → <expected> part"}},
		},
		{
			name:     "an indented line is not a declaration",
			body:     " Verify: echo → ok",
			verifies: nil, malformed: nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			verifies, malformed := Parse(tc.body)
			if !reflect.DeepEqual(verifies, tc.verifies) {
				t.Errorf("verifies = %+v, want %+v", verifies, tc.verifies)
			}
			if !reflect.DeepEqual(malformed, tc.malformed) {
				t.Errorf("malformed = %+v, want %+v", malformed, tc.malformed)
			}
		})
	}
}

func TestIsUnfilteredSuite(t *testing.T) {
	tests := []struct {
		command string
		want    bool
	}{
		{"go test ./...", true},
		{"go test -race ./...", true},
		{"/usr/local/go/bin/go test ./...", true},
		{"go test -count=1 ./...", true},
		{"go test -run X ./...", false},
		{"go test ./... -run X", false},
		{"go test ./internal/wait/", false},
		{"go test ./internal/briefverify/ -count=1", false},
		{"go vet ./...", false},
		{"go test", false},
		// SOH-807: a monorepo Verify line runs the suite from a
		// subdirectory; the -C pair between go and test is skipped when
		// reading the pair, and the directory is never resolved or read.
		{"go -C sub test ./...", true},
		{"go -C sub test -run X ./...", false},
		{"go -C sub test ./internal/wait/", false},
		{"go -C=sub test ./...", true},
		{"go -C=sub test -run X ./...", false},
		{"go test -C sub ./...", true},
		{"go -C ../.. test ./...", true},
		// Boundary forms: -C without its directory or without a test
		// after it is no go test command, and warns nothing.
		{"go -C", false},
		{"go -C=sub", false},
		{"go -C sub", false},
		{"go -C test ./...", false},
	}
	for _, tc := range tests {
		if got := IsUnfilteredSuite(tc.command); got != tc.want {
			t.Errorf("IsUnfilteredSuite(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}

func TestHeavyCommand(t *testing.T) {
	cases := []struct {
		command string
		custom  [][]string
		want    bool
	}{
		{"go test ./...", nil, true},
		{"go test -race ./...", nil, true},
		{"go test ./internal/wait/", nil, false},
		{"cargo clippy --workspace", nil, true},
		{"cargo clippy --all", nil, true},
		{"cargo test --workspace", nil, true},
		{"cargo test -p x name", nil, false},
		{"cargo test", nil, false},
		{"cargo build --workspace", nil, true},
		{"cargo build -p x", nil, false},
		{"cargo nextest run --workspace", nil, true},
		{"cargo nextest run -p x", nil, false},
		{"nice -n 15 cargo test --workspace", nil, true},
		{"nice -n 15 go test ./...", nil, true},
		{"npx e2e explore \"x\"", nil, true},
		{"e2e run tests/a.e2e.ts", nil, false},
		{"e2e run", nil, true},
		{"e2e explore", nil, true},
		{"playwright test tests/a.spec.ts", nil, false},
		{"playwright test", nil, true},
		{"tear test", nil, true},
		{"tear test --seed 1", nil, true},
		{"bunx playwright test", nil, true},
		{"pnpm exec cargo clippy --workspace", nil, true},
		{"pnpm dlx e2e run", nil, true},
		{"make e2e", [][]string{{"make", "e2e"}}, true},
		{"make e2e-docs", [][]string{{"make", "e2e"}}, false},
		{"make e2e extra", [][]string{{"make", "e2e"}}, true},
		{"scripts/full.sh", [][]string{{"scripts/full.sh"}}, true},
		{"scripts/full.sh", nil, false},
		{"go vet ./...", nil, false},
	}
	for _, tc := range cases {
		if got := IsHeavyCommand(tc.command, tc.custom); got != tc.want {
			t.Errorf("IsHeavyCommand(%q, %v) = %v, want %v", tc.command, tc.custom, got, tc.want)
		}
	}
}

func TestQueuedOrGatedAndUnwrap(t *testing.T) {
	if !IsQueuedOrGated("soho queue run --label a -- go test ./...") {
		t.Error("queue run with -- must count as queued")
	}
	if !IsQueuedOrGated("soho gate p 5m -- go test ./...") {
		t.Error("soho gate must count as gated")
	}
	if IsQueuedOrGated("go test ./...") {
		t.Error("plain go test must not count as queued")
	}
	if got := UnwrapQueueGate("soho queue run --label a -- cargo test --workspace"); got != "cargo test --workspace" {
		t.Errorf("UnwrapQueueGate(queue) = %q", got)
	}
	if got := UnwrapQueueGate("soho gate p 5m -- go test ./..."); got != "go test ./..." {
		t.Errorf("UnwrapQueueGate(gate) = %q", got)
	}
	if got := UnwrapQueueGate("cargo clippy --workspace"); got != "cargo clippy --workspace" {
		t.Errorf("UnwrapQueueGate(plain) = %q", got)
	}
}

// Class variants of the correction brief: F1 (program by place), F2 (a
// file by path or extension), F3 (wrapper only at the start).
func TestHeavyCommandClassVariants(t *testing.T) {
	t.Run("F1.1 launchers skip options with and without a value", func(t *testing.T) {
		for _, tc := range []struct {
			command string
			want    bool
		}{
			{"npx --yes e2e explore \"x\"", true},
			{"npx -y playwright test", true},
			{"npx --package e2e e2e explore", true},
			{"npx --package=e2e e2e explore", true},
			{"npx -p e2e e2e explore", true},
			{"npx -- cargo test --workspace", true},
			{"bunx --bun playwright test", true},
			{"bunx --package playwright playwright test", true},
			{"pnpm -C /app exec e2e explore", true},
			{"pnpm --dir /app exec e2e explore", true},
			{"pnpm --filter web exec e2e explore", true},
			{"pnpm --filter=web exec e2e explore", true},
			{"pnpm dlx --package playwright playwright test", true},
			{"cargo +nightly test --workspace", true},
			{"cargo +nightly-2026-01-01 clippy --all", true},
			{"cargo +nightly nextest run --workspace", true},
			{"cargo --manifest-path Cargo.toml test --workspace", true},
			{"cargo --manifest-path=Cargo.toml test --workspace", true},
			{"cargo --config a.toml test --workspace", true},
			{"cargo --color always test --workspace", true},
			{"cargo -Z build-std test --workspace", true},
			{"cargo -C /app test --workspace", true},
			{"cargo --locked test --workspace", true},
			{"nice --adjustment 15 cargo test --workspace", true},
			{"nice --adjustment=15 cargo test --workspace", true},
			{"nice -n15 cargo test --workspace", true},
			{"nice -15 cargo test --workspace", true},
			{"nice -n 15 -- cargo test --workspace", true},
			{"nice cargo test --workspace", true},
			{"npx --yes make e2e", true},
		} {
			custom := [][]string{{"make", "e2e"}}
			if got := IsHeavyCommand(tc.command, custom); got != tc.want {
				t.Errorf("F1.1 IsHeavyCommand(%q) = %v, want %v", tc.command, got, tc.want)
			}
		}
	})
	t.Run("F1.2 programs by path are heavy", func(t *testing.T) {
		for _, tc := range []string{
			"./node_modules/.bin/playwright test",
			"/usr/local/bin/cargo test --workspace",
			"/usr/bin/cargo clippy --all",
			"./bin/e2e explore",
			"./bin/tear test",
		} {
			if !IsHeavyCommand(tc, nil) {
				t.Errorf("F1.2 IsHeavyCommand(%q) = false, want true", tc)
			}
		}
	})
	t.Run("F1.3 light commands through launchers stay light", func(t *testing.T) {
		for _, tc := range []string{
			"npx -y prettier --check .",
			"cargo +nightly test -p x",
			"cargo --manifest-path Cargo.toml test -p x",
			"npx --yes go test ./internal/wait/",
			"nice -n 15 go test ./internal/wait/",
		} {
			if IsHeavyCommand(tc, nil) {
				t.Errorf("F1.3 IsHeavyCommand(%q) = true, want false", tc)
			}
		}
	})
	t.Run("F2.1 an option value in the next word is not a file", func(t *testing.T) {
		for _, tc := range []string{
			"playwright test --grep smoke",
			"playwright test --workers 4",
			"e2e run --workers 4",
			"e2e run --grep auth",
			"playwright test --project chromium",
			"e2e run --config playwright.config.ts",
			"playwright test --timeout 30000",
			"playwright test --reporter html",
			"playwright test --shard 1/4",
			"e2e run --shard 1/4",
			"playwright test --cwd ./app",
		} {
			if !IsHeavyCommand(tc, nil) {
				t.Errorf("F2.1 IsHeavyCommand(%q) = false, want true", tc)
			}
		}
	})
	t.Run("F2.2 a real file keeps the command light", func(t *testing.T) {
		for _, tc := range []string{
			"playwright test tests/a.spec.ts:12",
			"e2e run tests/a.e2e.ts",
			"playwright test tests/a.spec.ts",
			"e2e run ./tests/a.e2e.ts",
			"playwright test --project chromium tests/a.spec.ts",
			"playwright test --headed tests/a.spec.ts",
			"playwright test --config e2e/playwright.config.ts tests/a.spec.ts",
		} {
			if IsHeavyCommand(tc, nil) {
				t.Errorf("F2.2 IsHeavyCommand(%q) = true, want false", tc)
			}
		}
	})
}

func TestQueuedOrGatedClassVariants(t *testing.T) {
	t.Run("F3.1 a queue wrapper after nice still counts, one after echo does not", func(t *testing.T) {
		if !IsQueuedOrGated("nice soho gate p 5m -- go test ./...") {
			t.Error("nice soho gate must count as gated")
		}
		if !IsQueuedOrGated("nice -n 15 soho queue run --label a -- go test ./...") {
			t.Error("nice -n 15 soho queue run must count as queued")
		}
		if IsQueuedOrGated("echo soho queue run -- cargo clippy --workspace") {
			t.Error("echo soho queue run must not count as queued")
		}
		if IsQueuedOrGated("echo soho gate p 5m -- go test ./...") {
			t.Error("echo soho gate must not count as gated")
		}
		if got := UnwrapQueueGate("echo soho queue run -- cargo clippy --workspace"); got != "echo soho queue run -- cargo clippy --workspace" {
			t.Errorf("UnwrapQueueGate(echo) = %q, want unchanged", got)
		}
		if got := UnwrapQueueGate("soho queue run --label a -- soho queue run --label b -- cargo clippy --workspace"); got != "cargo clippy --workspace" {
			t.Errorf("UnwrapQueueGate(nested) = %q, want innermost payload", got)
		}
		if got := UnwrapQueueGate("nice -n 15 soho queue run --label a -- cargo clippy --workspace"); got != "cargo clippy --workspace" {
			t.Errorf("UnwrapQueueGate(nice queue) = %q, want payload", got)
		}
		if got := UnwrapQueueGate("soho queue run --label a -- nice -n 15 cargo test --workspace"); got != "nice -n 15 cargo test --workspace" {
			t.Errorf("UnwrapQueueGate(queue nice) = %q, want nice payload", got)
		}
	})
}

// SOH-944: Hard verify: has the grammar of Verify:, and neither kind reads
// the lines of the other.
func TestParseHard(t *testing.T) {
	body := "Verify: soft → ok\nHard verify: a -> b → exit 3\n Hard verify: indented → ok\n```\nHard verify: fenced → ok\n```\nHard verify: none\nHard verify: x → exit 256\nHard verify: y → text"
	verifies, malformed := ParseHard(body)
	if want := []Verify{{Line: 2, Command: "a -> b", Expect: "exit", ExitCode: 3}, {Line: 9, Command: "y", Expect: "text", Text: "text"}}; !reflect.DeepEqual(verifies, want) {
		t.Errorf("hard = %+v, want %+v", verifies, want)
	}
	if want := []Malformed{{Line: 7, Reason: "missing the → <expected> part"}, {Line: 8, Reason: "exit expects an integer from 0 to 255"}}; !reflect.DeepEqual(malformed, want) {
		t.Errorf("malformed = %+v, want %+v", malformed, want)
	}
	if soft, bad := Parse(body); len(soft) != 1 || soft[0].Command != "soft" || len(bad) != 0 {
		t.Errorf("Verify: read a hard line: %+v %+v", soft, bad)
	}
}
