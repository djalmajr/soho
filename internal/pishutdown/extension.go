package pishutdown

import (
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
)

// piShutdownTemplate is the TypeScript asset embedded in the Go binary, the
// same way the repo's managed Pi inbound extension is shipped as source text.
// It is consumed only by Pi's existing native extension runtime; no new
// runtime dependency is introduced.
//
//go:embed pi_shutdown.ts
var piShutdownTemplate string

// configToken appears exactly once in the template. Go replaces it with a
// single encoding/json literal before writing the launch-local asset.
const configToken = "__SOHO_PISHUTDOWN_CONFIG__"

type extensionConfig struct {
	ChannelDir string `json:"channelDir"`
	LaunchID   string `json:"launchID"`
}

// Extension renders the embedded TypeScript template for one launch. Because
// Prepare runs before terminal.run, the only data placed in the asset is the
// absolute channel directory and launch ID, as one JSON object literal:
// quotes, backslashes and control characters are escaped by encoding/json
// rather than by shell or code interpolation. The terminal address is read by
// the Pi child from its own HC_TERMINAL_ID at startup.
func Extension(launch *Launch) (string, error) {
	if launch == nil || launch.Dir == "" {
		return "", errors.New("pishutdown: nil launch")
	}
	if strings.Count(piShutdownTemplate, configToken) != 1 {
		return "", errors.New("pishutdown: extension template must carry one config token")
	}
	cfg := extensionConfig{
		ChannelDir: launch.Dir,
		LaunchID:   launch.LaunchID,
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return strings.Replace(piShutdownTemplate, configToken, string(b), 1), nil
}
