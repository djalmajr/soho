package dispatch

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SOH-774: a brief-quality suggestion that never refuses (not under
// brief_lint=strict either; brief_lint=off returns before this file runs):
// an edit-role brief whose lint tree carries a gitleaks gate — a
// .gitleaksignore file, or 'gitleaks' in .github/workflows/*, in
// .gitlab-ci.yml or in VALIDATION.md — and whose body mentions no gitleaks,
// is suggested to run `gitleaks dir <touched paths>` and record the clean
// result before the report. A builder once wrote a literal test key and the
// CI gate barred it; the historical scan then took down another MR's
// pipeline. The detection is the card's three signals, existence and
// plain-text checks only, with bounded reads.
const gitleaksGateReadLimit = 256 << 10

// briefGitleaksWarnings returns the SOH-774 warning of one edit-role brief
// against its lint tree. The caller appends it to Warnings only. An unknown
// tree (lintTree "") checks nothing: a gate cannot be proved where it
// cannot be read.
func briefGitleaksWarnings(brief, body, lintTree string) []string {
	if lintTree == "" {
		return nil
	}
	if strings.Contains(strings.ToLower(body), "gitleaks") {
		return nil
	}
	if !treeHasGitleaksGate(lintTree) {
		return nil
	}
	return []string{fmt.Sprintf("brief %s: the tree carries a gitleaks gate but the brief mentions no gitleaks: run 'gitleaks dir <touched paths>' and record the clean result before the report", brief)}
}

// treeHasGitleaksGate reports whether the tree carries the gate: the
// .gitleaksignore file exists, or 'gitleaks' appears case-insensitively in
// a regular file under .github/workflows/, in .gitlab-ci.yml or in
// VALIDATION.md. Every read is bounded by gitleaksGateReadLimit; a file
// that cannot be read, or is not a regular file, carries no signal.
func treeHasGitleaksGate(tree string) bool {
	if _, err := os.Stat(filepath.Join(tree, ".gitleaksignore")); err == nil {
		return true
	}
	if gitleaksFileMentionsGitleaks(filepath.Join(tree, ".gitlab-ci.yml")) {
		return true
	}
	if gitleaksFileMentionsGitleaks(filepath.Join(tree, "VALIDATION.md")) {
		return true
	}
	entries, err := os.ReadDir(filepath.Join(tree, ".github", "workflows"))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if gitleaksFileMentionsGitleaks(filepath.Join(tree, ".github", "workflows", entry.Name())) {
			return true
		}
	}
	return false
}

// gitleaksFileMentionsGitleaks reports whether one regular file carries the
// word 'gitleaks' in its first gitleaksGateReadLimit bytes, case-insensitively.
func gitleaksFileMentionsGitleaks(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, gitleaksGateReadLimit))
	if err != nil {
		return false
	}
	return bytes.Contains(bytes.ToLower(data), []byte("gitleaks"))
}
