package core

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The evidence folder of a report (SOH-838): when a report settles, wait
// keeps the files that it cites inside the worker's own mutation copy in
// "<report name without .md>.evidence/" beside the report, because release
// removes the copy. The folder belongs to its report: what removes the
// report removes the folder, and no reader takes it for a report.
const (
	// ReportEvidenceIndex is the file of an evidence folder with one line for
	// each kept file: the cited path, the kept file (relative to the folder,
	// with slashes) and its SHA-256, separated by tabs.
	ReportEvidenceIndex = "index.tsv"
	reportEvidenceExt   = ".evidence"
	// An evidence folder is built under this name and then renamed whole.
	reportEvidenceStagePrefix = ".soho-evidence-"
	reportEvidenceStageExt    = ".tmp"
)

// ReportEvidenceName is the name of the evidence folder of a report file
// name (or path): the ".md" gives place to ".evidence".
func ReportEvidenceName(report string) string {
	return strings.TrimSuffix(report, ".md") + reportEvidenceExt
}

// ReportEvidenceStageName is the name under which the folder is built before
// the rename that publishes it; token makes it unique.
func ReportEvidenceStageName(token string) string {
	return reportEvidenceStagePrefix + token + reportEvidenceStageExt
}

// ReportEvidenceOwner tells whether name is an evidence folder or a build
// folder that an interrupted wait left. For the first it gives the file name
// of the report that owns it; a build folder has no owner ("").
func ReportEvidenceOwner(name string) (report string, ok bool) {
	if strings.HasPrefix(name, reportEvidenceStagePrefix) && strings.HasSuffix(name, reportEvidenceStageExt) {
		return "", true
	}
	if stem, cut := strings.CutSuffix(name, reportEvidenceExt); cut && stem != "" {
		return stem + ".md", true
	}
	return "", false
}

// RemoveReportEvidence removes one evidence folder and returns how many files
// went with it. Only a real folder is removed: a link in its place stays, and
// so does what it points at.
func RemoveReportEvidence(dir string) int {
	if _, ok := ReportEvidenceOwner(filepath.Base(dir)); !ok {
		return 0
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return 0
	}
	files := 0
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files++
		}
		return nil
	})
	if os.RemoveAll(dir) != nil {
		return 0
	}
	return files
}
