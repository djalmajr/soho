package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkflowContract pins the triggers and the full/scoped job conditions
// of the two CI workflows: pull requests are scoped to the change (full
// suites only on the release PR to main out of draft, and on push to main),
// while push to main keeps the full matrix. The assertions are string-level:
// the workflow files are the contract under test, not a YAML parse.
func TestWorkflowContract(t *testing.T) {
	root := filepath.Join("..", "..")

	check := readWorkflow(t, root, "check.yml")
	image := readWorkflow(t, root, "container-image.yml")

	const full = `github.event_name == 'push' || (github.base_ref == 'main' && github.event.pull_request.draft == false)`

	for _, file := range []struct {
		name string
		text string
	}{
		{"check.yml", check},
		{"container-image.yml", image},
	} {
		if !strings.Contains(file.text, "types: [opened, synchronize, reopened, ready_for_review]") {
			t.Errorf("%s: pull_request trigger must listen to [opened, synchronize, reopened, ready_for_review]", file.name)
		}
		if !strings.Contains(file.text, "branches: [main]") {
			t.Errorf("%s: push trigger must keep the main branch filter", file.name)
		}
	}

	// check.yml: the full matrix job runs only when full, and the scoped
	// job runs only when not full.
	if countOf(check, "if: "+full+"\n") != 1 {
		t.Errorf("check.yml: full-job condition %q must appear exactly once, got %d", full, countOf(check, "if: "+full+"\n"))
	}
	if !strings.Contains(check, "if: ${{ !("+full+") }}\n") {
		t.Errorf("check.yml: scoped-job condition must negate the full condition inside ${{ }}")
	}
	// The scoped job tests the merge of the pull request into its base
	// (github.sha), not the head commit: a head that predates a tool added to
	// the base would not contain it (PR #547 failed on cmd/soho-ci-affected).
	if strings.Contains(check, "pull_request.head.sha") {
		t.Errorf("check.yml: the scoped job must check out github.sha (the merge ref), not the pull request head")
	}
	if countOf(check, "CHECK_SHA: ${{ github.sha }}\n") != 2 {
		t.Errorf("check.yml: both jobs must check out github.sha, got %d", countOf(check, "CHECK_SHA: ${{ github.sha }}\n"))
	}
	// A YAML scalar that starts with '!' is a tag, not an expression: GitHub
	// refuses the workflow. Negations must sit inside ${{ }}.
	for name, body := range map[string]string{"check.yml": check, "container-image.yml": image} {
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "if: !") {
				t.Errorf("%s: %q starts with '!', which YAML reads as a tag", name, strings.TrimSpace(line))
			}
		}
	}
	if !strings.Contains(check, "name: Go (scoped)") {
		t.Errorf("check.yml: the scoped job must be named Go (scoped)")
	}
	if !strings.Contains(check, "go run ./cmd/soho-ci-affected --base ") {
		t.Errorf("check.yml: the scoped job must run the soho-ci-affected command")
	}

	// container-image.yml: the image job runs only when full.
	if countOf(image, "if: "+full+"\n") != 1 {
		t.Errorf("container-image.yml: image-job condition must appear exactly once, got %d", countOf(image, "if: "+full+"\n"))
	}
}

func readWorkflow(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", name))
	if err != nil {
		t.Fatalf("read workflow %s: %v", name, err)
	}
	return string(data)
}

func countOf(text, needle string) int {
	if needle == "" {
		return 0
	}
	return strings.Count(text, needle)
}
