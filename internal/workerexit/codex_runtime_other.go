//go:build !((darwin && !ios) || (linux && !android))

package workerexit

import "errors"

// CodexEndpointFile mirrors the Unix leaf name so state indexing still
// compiles on unsupported hosts; no private rendezvous can be owned there.
const CodexEndpointFile = "codex-remote.sock"

var (
	ErrCodexOption   = errors.New("workerexit: incompatible codex launch option")
	ErrCodexLaunch   = errors.New("workerexit: invalid codex launch")
	ErrCodexEndpoint = errors.New("workerexit: codex endpoint is not owned by this launch")
)

// CodexOptions is the typed caller option set. It is inert on an unsupported
// platform but keeps the shared API compilable there.
type CodexOptions struct {
	Model        string
	Effort       string
	Approval     []string
	Presentation []string
	Extra        []string
	ServerArgs   []string
}

func (o CodexOptions) Args() []string  { return nil }
func (o CodexOptions) Validate() error { return ErrUnsupported }

type CodexLaunch struct {
	Executable string
	Project    string
	Options    CodexOptions
}

type CodexStatus string

const (
	CodexNormal      CodexStatus = "normal"
	CodexAbnormal    CodexStatus = "abnormal"
	CodexIndependent CodexStatus = "independent"
	CodexTimeout     CodexStatus = "timeout"
	CodexNoReady     CodexStatus = "no-ready"
	CodexRefused     CodexStatus = "refused"
)

type CodexResult struct {
	Status     CodexStatus
	Code       int
	ServerCode int
	TUICode    int
	Requested  bool
}

// RunCodex is unavailable where the adapter has no private local socket and no
// supported child-signal contract. It compiles so the launcher still builds.
func RunCodex(string, CodexLaunch) (CodexResult, error) {
	return CodexResult{Status: CodexRefused, Code: 125}, ErrUnsupported
}
