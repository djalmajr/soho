// release-status reports the facts of the release round a release branch
// carries: the branch and its version (from the branch name only), the
// release PR (head = release branch, base = main) with its state and draft
// flag, the newest v* tag, the scope items of the PR body with their state
// (merged, open or pending, from the forge — never from the checkbox) and
// the merged PRs whose key is not in the scope list. It is read-only and
// runs under SOHO_NOWRITE=1; the forge half is GitHub-only through the
// authenticated `gh` CLI, argv, no shell, with one bounded attempt per
// call. A non-GitHub remote, a missing gh or an error leaves the local
// facts reported and the forge facts unknown — the command never guesses.
package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/release"
)

// releaseStatusTimeoutMs bounds one forge call. Both calls run sequentially,
// one attempt each, under the team panel's 60 s read budget.
const releaseStatusTimeoutMs = 15_000

// releaseStatusGitTimeoutMs bounds one local git call.
const releaseStatusGitTimeoutMs = 10_000

// releaseStatus is the facts the command reports. Release is "" on a
// non-release branch (the caller reports "unknown"); ReleasePR, Features
// and Extra are nil and Unknown carries the cause on a forge failure;
// otherwise the values the forge and git answered with.
type releaseStatus struct {
	Release   string
	Branch    string
	LastTag   string
	ReleasePR *releaseStatusPR
	Features  []releaseStatusFeature
	Extra     []releaseStatusExtra
	// Unknown carries the cause behind the unknown forge facts ("" when the
	// forge answered). The same cause covers the release PR line and the
	// features line.
	Unknown string
}

type releaseStatusPR struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
	URL    string `json:"url"`
}

type releaseStatusFeature struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Checked bool   `json:"checked"`
	State   string `json:"state"` // "merged" | "open" | "pending"
	PR      int    `json:"pr,omitempty"`
}

type releaseStatusExtra struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	PR    int    `json:"pr"`
}

func cmdReleaseStatus(argv []string, env platform.Env) int {
	fs := flag.NewFlagSet("release-status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "print the facts as one JSON object")
	branchFlag := fs.String("branch", "", "release branch to inspect (default: the current branch when it is a release branch, else the highest release/<X.Y.Z> branch)")
	noPR := fs.Bool("no-pr", false, "skip the forge entirely (no PR state, no features)")
	if err := fs.Parse(argv); err != nil {
		platform.Die("release-status: "+err.Error(), 2)
	}
	if fs.NArg() > 0 {
		platform.Die("release-status: unexpected arguments: "+strings.Join(fs.Args(), " "), 2)
	}
	if *branchFlag != "" && strings.HasPrefix(*branchFlag, "--") {
		platform.Die("release-status: --branch expects a branch name", 2)
	}
	facts, code, cause := gatherReleaseStatus(*branchFlag, *noPR, env)
	if code != 0 {
		platform.Die(cause, code)
	}
	if *jsonOut {
		if err := writeReleaseStatusJSON(platform.Stdout, facts); err != nil {
			platform.Die("release-status: encoding the facts: "+err.Error(), 1)
		}
		return 0
	}
	writeReleaseStatusText(platform.Stdout, facts)
	return 0
}

// gatherReleaseStatus reads the repository and (unless skipped) the forge.
// The (code, cause) pair is only nonzero when the repository cannot be
// read; every forge failure is a reported fact, never an exit-1 error.
func gatherReleaseStatus(branchFlag string, noPR bool, env platform.Env) (releaseStatus, int, string) {
	cwd, err := os.Getwd()
	if err != nil {
		return releaseStatus{}, 1, "release-status: cannot resolve the working directory: " + err.Error()
	}
	inside, err := gitRun(env, cwd, releaseStatusGitTimeoutMs, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return releaseStatus{}, 1, "release-status: " + err.Error()
	}
	if strings.TrimSpace(inside) != "true" {
		return releaseStatus{}, 1, "release-status: not inside a git repository"
	}
	current, err := gitRun(env, cwd, releaseStatusGitTimeoutMs, "branch", "--show-current")
	if err != nil {
		return releaseStatus{}, 1, "release-status: " + err.Error()
	}
	current = strings.TrimSpace(current)
	if current == "" {
		current = "HEAD"
	}
	branches, err := gitRun(env, cwd, releaseStatusGitTimeoutMs, "for-each-ref", "--format=%(refname:short)", "refs/heads", "refs/remotes")
	if err != nil {
		return releaseStatus{}, 1, "release-status: " + err.Error()
	}
	tags, err := gitRun(env, cwd, releaseStatusGitTimeoutMs, "tag", "--list", "v*")
	if err != nil {
		return releaseStatus{}, 1, "release-status: " + err.Error()
	}
	branch, version := resolveReleaseBranch(branchFlag, current, branches)
	facts := releaseStatus{
		Release: version,
		Branch:  branch,
		LastTag: release.NewestTag(strings.Fields(tags)),
	}
	if noPR {
		facts.Unknown = "--no-pr"
		return facts, 0, ""
	}
	if version == "" {
		facts.Unknown = "not a release branch"
		return facts, 0, ""
	}
	gatherReleasePR(&facts, branch, env, cwd)
	return facts, 0, ""
}

// resolveReleaseBranch picks the release branch the facts are reported
// about: the flag when given, else the current branch when it is a release
// branch, else the highest release/<X.Y.Z> among the local and origin/
// branches, else the raw current branch. Version comes from the branch
// name only — anything that is not release/<X.Y.Z> reports "".
func resolveReleaseBranch(flag string, current string, branchesOutput string) (string, string) {
	best := ""
	bestVersion := ""
	seen := map[string]bool{}
	for _, line := range strings.Split(branchesOutput, "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		short := name
		if strings.HasPrefix(name, "origin/") {
			short = strings.TrimPrefix(name, "origin/")
		}
		if !strings.HasPrefix(short, "release/") {
			continue
		}
		version := release.VersionFromBranch(short)
		if version == "" {
			continue
		}
		if seen[short] {
			// A local branch wins over the same origin/ branch.
			continue
		}
		seen[short] = true
		if best == "" || release.CompareBranchVersions(short, best) > 0 {
			best, bestVersion = short, version
		}
	}
	if flag != "" {
		return flag, release.VersionFromBranch(flag)
	}
	if version := release.VersionFromBranch(current); version != "" {
		return current, version
	}
	if best != "" {
		return best, bestVersion
	}
	return current, ""
}

// gatherReleasePR runs the two forge calls. Every failure — a missing or
// non-GitHub remote, a missing gh, an error or a timeout — leaves the
// local facts reported and the forge facts unknown, with the cause on the
// shared Unknown field; the command never guesses.
func gatherReleasePR(facts *releaseStatus, branch string, env platform.Env, cwd string) {
	host, cause := originHost(env, cwd)
	if cause != nil {
		facts.Unknown = cause.Error()
		return
	}
	if host != "github.com" {
		facts.Unknown = "non-GitHub remote: " + host
		return
	}
	gh, ok := platform.FindExecutable("gh", env, platform.Current())
	if !ok {
		facts.Unknown = "gh not found"
		return
	}
	pr, scope, err := releasePRFacts(gh, env, cwd, branch)
	if err != nil {
		facts.Unknown = err.Error()
		return
	}
	features, extras, err := mergedExtras(gh, env, cwd, branch, scope)
	if err != nil {
		facts.Unknown = err.Error()
		return
	}
	facts.ReleasePR = pr
	facts.Features = features
	facts.Extra = extras
}

// originHost reads the origin remote of the repository. A missing remote
// and an unparseable URL give a cause.
func originHost(env platform.Env, cwd string) (string, error) {
	out, err := gitRun(env, cwd, releaseStatusGitTimeoutMs, "remote", "get-url", "origin")
	if err != nil {
		return "", fmt.Errorf("no origin remote")
	}
	url := strings.TrimSpace(out)
	host := remoteHost(url)
	if host == "" {
		return "", fmt.Errorf("unparseable origin remote: %s", url)
	}
	return host, nil
}

// remoteHost parses the host of a git remote URL: the ssh/https URL-like
// form and the scp-like `host:path` form. Anything else gives "".
func remoteHost(url string) string {
	if idx := strings.Index(url, "://"); idx >= 0 {
		rest := url[idx+3:]
		if at := strings.Index(rest, "@"); at >= 0 {
			rest = rest[at+1:]
		}
		if i := strings.IndexAny(rest, "/:"); i >= 0 {
			return rest[:i]
		}
		return rest
	}
	rest := url
	if at := strings.Index(rest, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	if i := strings.Index(rest, ":"); i > 0 {
		return rest[:i]
	}
	return ""
}

// releasePRFacts makes the release PR call (head = release branch,
// base = main) and derives the scope items from the release PR's body. A
// failure of the call, or of its answer, rejects the whole facts.
func releasePRFacts(gh string, env platform.Env, cwd string, branch string) (*releaseStatusPR, []releaseStatusFeature, error) {
	out, err := runGH(gh, env, cwd, "pr", "list", "--head", branch, "--base", "main", "--state", "all", "--json", "number,url,isDraft,state,body", "--limit", ghListLimit)
	if err != nil {
		return nil, nil, err
	}
	var items []releasePRBodyItem
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		return nil, nil, fmt.Errorf("gh returned an unparseable release PR list")
	}
	scope := []releaseStatusFeature{}
	if len(items) == 0 {
		return nil, scope, nil
	}
	best := items[0]
	for _, item := range items[1:] {
		if item.Number > best.Number {
			best = item
		}
	}
	pr := &releaseStatusPR{
		Number: best.Number,
		State:  normalizePRState(best.State),
		Draft:  best.IsDraft,
		URL:    release.SanitizeLine(best.URL),
	}
	for _, item := range release.ParseScopeBody(best.Body) {
		scope = append(scope, releaseStatusFeature{
			Key:     item.Key,
			Title:   item.Title,
			Checked: item.Checked,
			State:   "pending",
		})
	}
	return pr, scope, nil
}

// mergedExtras makes the merged-features call (base = release branch) and
// gives every scope item its state from the merged and open PRs; merged
// wins over open, and the forge's list order is kept for the extras. The
// caller rejects the whole facts on a failure.
func mergedExtras(gh string, env platform.Env, cwd string, branch string, scope []releaseStatusFeature) ([]releaseStatusFeature, []releaseStatusExtra, error) {
	out, err := runGH(gh, env, cwd, "pr", "list", "--base", branch, "--state", "all", "--json", "number,title,headRefName,state,isDraft,url,mergedAt", "--limit", ghListLimit)
	if err != nil {
		return nil, nil, err
	}
	var items []mergedPRItem
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		return nil, nil, fmt.Errorf("gh returned an unparseable PR list")
	}
	type keyPR struct {
		number int
		title  string
	}
	merged := map[string]keyPR{}
	open := map[string]keyPR{}
	var mergedKeys []string
	seenMerged := map[string]bool{}
	for _, item := range items {
		state := normalizePRState(item.State)
		if state != "merged" && state != "open" {
			continue
		}
		key := keyForPR(item.HeadRefName, item.Title, item.Number)
		title := release.SanitizeLine(item.Title)
		if state == "merged" {
			if _, seen := merged[key]; !seen {
				mergedKeys = append(mergedKeys, key)
				seenMerged[key] = true
			}
			// Highest number wins, so a second merged PR with the same key
			// replaces the first.
			if current, ok := merged[key]; !ok || item.Number > current.number {
				merged[key] = keyPR{item.Number, title}
			}
			continue
		}
		if current, ok := open[key]; !ok || item.Number > current.number {
			open[key] = keyPR{item.Number, title}
		}
	}
	// Keep the slice non-nil so the JSON says "features": [] when the forge
	// answered with an empty body, distinguishing it from null (unknown).
	if scope == nil {
		scope = []releaseStatusFeature{}
	}
	inScope := map[string]bool{}
	for _, item := range scope {
		inScope[item.Key] = true
	}
	for i := range scope {
		key := scope[i].Key
		if m, ok := merged[key]; ok {
			scope[i].State = "merged"
			scope[i].PR = m.number
			continue
		}
		if o, ok := open[key]; ok {
			scope[i].State = "open"
			scope[i].PR = o.number
			continue
		}
		scope[i].State = "pending"
		scope[i].PR = 0
	}
	// Extras keep the forge's list order; a merged key with more than one
	// entry appears once, keyed by the highest-numbered PR.
	extra := []releaseStatusExtra{}
	for _, key := range mergedKeys {
		if inScope[key] {
			continue
		}
		m := merged[key]
		extra = append(extra, releaseStatusExtra{Key: key, Title: m.title, PR: m.number})
	}
	return scope, extra, nil
}

type releasePRBodyItem struct {
	Number  int    `json:"number"`
	URL     string `json:"url"`
	IsDraft bool   `json:"isDraft"`
	State   string `json:"state"`
	Body    string `json:"body"`
}

type mergedPRItem struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	HeadRefName string `json:"headRefName"`
	State       string `json:"state"`
}

func normalizePRState(state string) string {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "OPEN":
		return "open"
	case "MERGED":
		return "merged"
	case "CLOSED":
		return "closed"
	}
	return "unknown"
}

// keyForPR derives the key of a merged or open PR: the head branch name
// first, then the title, then the bare #-number.
func keyForPR(headRefName string, title string, number int) string {
	if key := release.KeyFromBranch(headRefName); key != "" {
		return key
	}
	if key := release.KeyFromTitle(title); key != "" {
		return key
	}
	return "#" + strconv.Itoa(number)
}

// ghListLimit lifts gh pr list above its default of 30 rows, so a release
// with many PRs still reports every merged card (one bounded page).
const ghListLimit = "1000"

func runGH(gh string, env platform.Env, cwd string, args ...string) (string, error) {
	result := platform.RunExecutable(gh, args, platform.RunOptions{
		Env:       env,
		Platform:  platform.Current(),
		Cwd:       cwd,
		TimeoutMs: releaseStatusTimeoutMs,
	})
	if result.TimedOut {
		return "", fmt.Errorf("gh timed out after %ds", releaseStatusTimeoutMs/1000)
	}
	if result.Error != "" {
		return "", fmt.Errorf("gh spawn failed: %s", result.Error)
	}
	if result.NotFound {
		return "", fmt.Errorf("gh not found")
	}
	if result.Status == nil || *result.Status != 0 {
		code := -1
		if result.Status != nil {
			code = *result.Status
		}
		detail := strings.TrimSpace(release.SanitizeLine(result.Stderr))
		if detail == "" {
			detail = strings.TrimSpace(release.SanitizeLine(result.Stdout))
		}
		if detail == "" {
			return "", fmt.Errorf("gh exited %d", code)
		}
		return "", fmt.Errorf("gh exited %d: %s", code, detail)
	}
	return result.Stdout, nil
}

// gitRun runs git in the repository. A failure carries a one-line cause.
func gitRun(env platform.Env, cwd string, timeoutMs int, args ...string) (string, error) {
	// SOH-879: the scrub lives inside gitRun, so every release-status probe
	// runs under the shared list: an inherited GIT_DIR, GIT_WORK_TREE,
	// GIT_CONFIG_PARAMETERS, GIT_CONFIG_COUNT pair or GIT_CEILING_DIRECTORIES
	// cannot redirect a probe into the caller's repository, and an inherited
	// GIT_TRACE cannot make Git write trace output to a caller-chosen file
	// (gitenv). Arguments and timeouts are unchanged.
	env = platform.Env(gitenv.Scrub(env))
	bin, ok := platform.FindExecutable("git", env, platform.Current())
	if !ok {
		return "", fmt.Errorf("git not found")
	}
	result := platform.RunExecutable(bin, append([]string{"-C", cwd}, args...), platform.RunOptions{
		Env:       env,
		Platform:  platform.Current(),
		Cwd:       cwd,
		TimeoutMs: timeoutMs,
	})
	if result.TimedOut {
		return "", fmt.Errorf("git timed out after %ds", timeoutMs/1000)
	}
	if result.Error != "" {
		return "", fmt.Errorf("git spawn failed: %s", result.Error)
	}
	if result.NotFound {
		return "", fmt.Errorf("git not found")
	}
	if result.Status == nil || *result.Status != 0 {
		code := -1
		if result.Status != nil {
			code = *result.Status
		}
		detail := strings.TrimSpace(result.Stderr)
		if detail == "" {
			detail = "git exited " + strconv.Itoa(code)
		}
		return "", fmt.Errorf("git %s", detail)
	}
	return result.Stdout, nil
}

// releaseFacts prints the release version: "" when unknown becomes "unknown".
func releaseFacts(version string) string {
	if version == "" {
		return "unknown"
	}
	return version
}

func writeReleaseStatusText(w io.Writer, facts releaseStatus) {
	fmt.Fprintf(w, "release: %s\n", releaseFacts(facts.Release))
	fmt.Fprintf(w, "branch: %s\n", facts.Branch)
	if facts.Unknown != "" {
		fmt.Fprintf(w, "release PR: unknown (%s)\n", facts.Unknown)
	} else if facts.ReleasePR == nil {
		fmt.Fprintln(w, "release PR: none")
	} else {
		flags := ""
		if facts.ReleasePR.Draft {
			flags = ", draft"
		}
		fmt.Fprintf(w, "release PR: #%d (%s%s)\n", facts.ReleasePR.Number, facts.ReleasePR.State, flags)
	}
	lastTag := facts.LastTag
	if lastTag == "" {
		lastTag = "none"
	}
	fmt.Fprintf(w, "last tag: %s\n", lastTag)
	if facts.Unknown != "" {
		fmt.Fprintf(w, "features: unknown (%s)\n", facts.Unknown)
		return
	}
	if len(facts.Features) == 0 {
		fmt.Fprintln(w, "features: none")
	} else {
		fmt.Fprintln(w, "features:")
		for _, feature := range facts.Features {
			checkbox := "[ ]"
			if feature.Checked {
				checkbox = "[x]"
			}
			line := "- " + checkbox + " " + feature.Key
			if feature.Title != "" {
				line += " " + feature.Title
			}
			switch feature.State {
			case "merged":
				line += fmt.Sprintf(" — merged (#%d)", feature.PR)
			case "open":
				line += fmt.Sprintf(" — open (#%d)", feature.PR)
			default:
				line += " — pending"
			}
			fmt.Fprintln(w, line)
		}
	}
	if len(facts.Extra) == 0 {
		fmt.Fprintln(w, "extra merged: none")
		return
	}
	fmt.Fprintln(w, "extra merged:")
	for _, extra := range facts.Extra {
		line := "- " + extra.Key
		if extra.Title != "" {
			line += " " + extra.Title
		}
		line += fmt.Sprintf(" — merged (#%d)", extra.PR)
		fmt.Fprintln(w, line)
	}
}

type statusJSON struct {
	Schema           int                    `json:"schema"`
	Release          string                 `json:"release"`
	Branch           string                 `json:"branch"`
	LastTag          string                 `json:"last_tag"`
	ReleasePR        *releaseStatusPR       `json:"release_pr"`
	ReleasePRUnknown string                 `json:"release_pr_unknown,omitempty"`
	Features         []releaseStatusFeature `json:"features"`
	Extra            []releaseStatusExtra   `json:"extra"`
	FeaturesUnknown  string                 `json:"features_unknown,omitempty"`
}

func writeReleaseStatusJSON(w io.Writer, facts releaseStatus) error {
	out := statusJSON{
		Schema:           1,
		Release:          releaseFacts(facts.Release),
		Branch:           facts.Branch,
		LastTag:          facts.LastTag,
		ReleasePR:        facts.ReleasePR,
		Features:         facts.Features,
		Extra:            facts.Extra,
		ReleasePRUnknown: facts.Unknown,
		FeaturesUnknown:  facts.Unknown,
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, string(data)); err != nil {
		return err
	}
	return nil
}
