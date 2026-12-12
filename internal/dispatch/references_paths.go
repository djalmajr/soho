package dispatch

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// RewriteReferencePaths rewrites every `../references/<name>.md` link target
// in a role body to the absolute path of that file in the effective skill
// directory, so a worker following the link from the composed prompt (whose
// cwd and state dir are not the skill tree) can open it. A target whose file
// does not exist in the skill directory is left relative and produces no
// error, a `#anchor` suffix is preserved, other links are left alone, and a
// `../references/` string inside an inline code span (between backticks) is
// unchanged. The skill directory is resolved lazily through the same
// SkillDir the role lookup uses, so a body without any target needs none.
func RewriteReferencePaths(body string, env platform.Env) string {
	const prefix = "../references/"
	var out strings.Builder
	out.Grow(len(body))
	skillDir := ""
	resolved := false
	codeRun := 0
	for i := 0; i < len(body); {
		if body[i] == '`' {
			j := i
			for j < len(body) && body[j] == '`' {
				j++
			}
			run := j - i
			if codeRun == 0 {
				codeRun = run
			} else if run == codeRun {
				codeRun = 0
			}
			out.WriteString(body[i:j])
			i = j
			continue
		}
		if codeRun == 0 && strings.HasPrefix(body[i:], prefix) && (i == 0 || !isReferencePathByte(body[i-1])) {
			j := i + len(prefix)
			for j < len(body) && isReferencePathByte(body[j]) {
				j++
			}
			name := body[i+len(prefix) : j]
			filePart, anchor := splitReferenceAnchor(name)
			if filePart != "" && strings.HasSuffix(filePart, ".md") {
				if !resolved {
					skillDir = platform.SkillDir(env)
					if abs, err := filepath.Abs(skillDir); err == nil {
						skillDir = abs
					}
					resolved = true
				}
				candidate := filepath.Join(skillDir, "references", filepath.FromSlash(filePart))
				if _, err := os.Stat(candidate); err == nil {
					out.WriteString(candidate)
					out.WriteString(anchor)
					i = j
					continue
				}
			}
			out.WriteString(body[i:j])
			i = j
			continue
		}
		out.WriteByte(body[i])
		i++
	}
	return out.String()
}

func splitReferenceAnchor(name string) (filePart, anchor string) {
	if idx := strings.IndexByte(name, '#'); idx >= 0 {
		return name[:idx], name[idx:]
	}
	return name, ""
}

// isReferencePathByte reports the bytes a link target may carry after
// `../references/`: a filename, a subpath separator, or a `#anchor` start.
func isReferencePathByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	switch b {
	case '.', '_', '-', '/', '#', '%':
		return true
	}
	return false
}
