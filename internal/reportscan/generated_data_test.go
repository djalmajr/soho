package reportscan

import "testing"

func TestGeneratedDataOrigins(t *testing.T) {
	text := "# Report\n\n## Files changed\n\n- `out/data.jsonl` — rows\n\n## Generated data\n\n- `out/data.jsonl`: from `data/raw.csv`, with `go run ./cmd/convert`\n- `out/synth.csv`: synthetic, asked by the brief\n- `out/only-path.jsonl`\n- `out/empty-after-colon.jsonl`: \n\n## Other\n\n- `out/ignored.jsonl`: from `x`, with `y`\n"
	got := GeneratedDataOrigins(text)
	if !got["out/data.jsonl"] || !got["out/synth.csv"] {
		t.Fatalf("origins = %v, want data.jsonl and synth.csv", got)
	}
	if got["out/only-path.jsonl"] || got["out/empty-after-colon.jsonl"] || got["out/ignored.jsonl"] {
		t.Fatalf("origins = %v, want only-path, empty-after-colon and later-section items out", got)
	}
}

func TestGeneratedDataOriginsUnquotedAndFenced(t *testing.T) {
	text := "## Generated data\n\n- out/plain.jsonl: from raw, with convert\n\n```\n## Generated data\n\n- out/fenced.jsonl: from raw, with convert\n```\n"
	got := GeneratedDataOrigins(text)
	if !got["out/plain.jsonl"] {
		t.Fatalf("origins = %v, want plain.jsonl", got)
	}
	if got["out/fenced.jsonl"] {
		t.Fatalf("origins = %v, fenced item must not count", got)
	}
}

func TestHasBlockedMissingInput(t *testing.T) {
	if !HasBlockedMissingInput("- [partial] BLOCKED: missing input `data/raw.csv`\n") {
		t.Fatal("BLOCKED with a missing input must count")
	}
	if HasBlockedMissingInput("- [done] BLOCKED item was unblocked\n") {
		t.Fatal("a BLOCKED word without a missing input must not count")
	}
	if HasBlockedMissingInput("- [partial] missing input `data/raw.csv`\n") {
		t.Fatal("a missing input without BLOCKED must not count")
	}
	for _, phrase := range []string{"missing", "absent", "not found", "does not exist", "no input"} {
		if !HasBlockedMissingInput("- [partial] BLOCKED: `data/raw.csv` " + phrase + "\n") {
			t.Fatalf("phrase %q must count", phrase)
		}
	}
	if HasBlockedMissingInput("- [partial] BLOCKED: the command failed\n") {
		t.Fatal("BLOCKED with none of the phrases must not count")
	}
}

func TestGeneratedDataOriginsLeaveOutComments(t *testing.T) {
	text := "## Generated data\n\n<!-- example:\n- `out/a.jsonl`: from `raw/a.csv`, with `make a`\n-->\n- `out/b.jsonl`: from `raw/b.csv`, with `make b`\n\n```\n- `out/c.jsonl`: from `raw/c.csv`, with `make c`\n```\n"
	got := GeneratedDataOrigins(text)
	if len(got) != 1 || !got["out/b.jsonl"] {
		t.Fatalf("origins = %v, want only out/b.jsonl", got)
	}
}
