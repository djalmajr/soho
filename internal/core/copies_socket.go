package core

import (
	"fmt"

	"github.com/djalmajr/soho/internal/platform"
)

// CopiesSocketPathMargin is the headroom added to the effective copies
// root's byte length before comparing it with the platform's sun_path
// limit: a mutation copy (its soho-mutation-* directory, project-relative
// paths, test socket files) lives below the root, so a root within this
// margin of the limit can already produce over-limit socket paths.
const CopiesSocketPathMargin = 40

// CopiesSocketLimit is the platform's sun_path byte limit (104 on darwin,
// 108 on linux); 0 means no check (windows has no sun_path).
func CopiesSocketLimit(goos string) int {
	switch goos {
	case "darwin":
		return 104
	case "linux":
		return 108
	default:
		return 0
	}
}

// CopiesSocketWarning is the one-line doctor warning for a copies root
// whose byte length plus CopiesSocketPathMargin passes the limit, or ""
// when it does not (exactly at the limit does not warn).
func CopiesSocketWarning(root, goos string) string {
	limit := CopiesSocketLimit(goos)
	if limit == 0 || len(root)+CopiesSocketPathMargin <= limit {
		return ""
	}
	return fmt.Sprintf("copies root %s is %d bytes: Unix socket paths inside a mutation copy can pass the %d-byte limit and make socket tests fail only in the copy; set copies_dir to a shorter directory (soho config set copies_dir <path> --user)", root, len(root), limit)
}

// CopiesSocketRootWarning computes the warning for the effective copies
// root (copies_dir, or TMPDIR when unset) under goos. An invalid
// copies_dir yields "" — doctor stays silent rather than guessing a root.
func CopiesSocketRootWarning(ctx *Config, env platform.Env, cwd, goos string) string {
	root, _, err := CopiesParent(ctx, env, cwd)
	if err != nil {
		return ""
	}
	return CopiesSocketWarning(root, goos)
}
