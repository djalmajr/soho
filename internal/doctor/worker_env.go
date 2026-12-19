package doctor

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// doctorWorkerEnv warns about the worker.env.<NAME> keys of the project and
// user configuration files that a spawn refuses (SOH-860 stage b). The
// spawn reads the family through the loader (internal/spawn/worker_env.go
// resolveWorkerEnv), so this check reads the same loaded layers: the
// defaults and session layers are not configuration files the user edits
// for the family and stay out. One line per bad key of one file, naming the
// file and the key and never the value: a name the spawn refuses (reserved,
// malformed or empty, with the family's own fixed reason from
// core.WorkerEnvNameRefusal — the one rule, never a second copy of it), and
// a key whose spelling is not the family's but whose normalized key lands in
// it anyway (SOH-867: `worker-env.FOO` normalizes to `worker_env_FOO`, the
// stored prefix the loader reads, so `config get` calls the key unknown
// while the worker still receives it).
func doctorWorkerEnv(ctx *core.Config, env platform.Env, s *Say) {
	if ctx == nil {
		return
	}
	for _, source := range []string{"project", "user"} {
		layer := configLayerBySource(ctx, source)
		if layer == nil {
			continue
		}
		file := layer.File
		if source == "user" {
			// Home-relative, like the override warning: the line names the
			// file without printing the machine's home.
			file = displayUserConfigFile(file, env)
		}
		warned := make(map[string]bool, len(layer.OriginalKeys))
		for _, raw := range layer.OriginalKeys {
			if warned[raw] {
				continue
			}
			problem, bad := workerEnvKeyProblem(raw)
			if !bad {
				continue
			}
			warned[raw] = true
			s.Warning(fmt.Sprintf("config: %s: %s", file, problem))
		}
	}
}

// workerEnvKeyProblem returns the one-line reason a raw config-file key is a
// bad worker.env key, and whether it is one. A key outside the family — the
// loader stores it under a name that carries no family prefix — is not one.
func workerEnvKeyProblem(raw string) (string, bool) {
	stored := core.NormalizeKey(raw)
	if _, inFamily := core.WorkerEnvNameFromKey(stored); !inFamily {
		return "", false
	}
	if !workerEnvSpelling(raw) {
		return raw + " is not a worker.env key (the family is spelled worker.env.<NAME>); key normalization still lands it in the worker environment", true
	}
	if refusal := core.WorkerEnvNameRefusal(workerEnvRawName(raw, stored)); refusal != "" {
		return refusal + "; a spawn reading this file exits 2", true
	}
	return "", false
}

// workerEnvSpelling reports whether raw carries one of the two spellings the
// configuration accepts for the family: the dotted one a user writes and
// `config set` prints, and the loader's stored one. Any other raw spelling
// that NormalizeKey folds into the family prefix is a wrong prefix, not a
// member (SOH-867).
func workerEnvSpelling(raw string) bool {
	return strings.HasPrefix(raw, "worker.env.") || strings.HasPrefix(raw, "worker_env_")
}

// workerEnvRawName returns the NAME the spawn validates for a raw file key:
// the file's own spelling under the dotted prefix — the loader keeps it in
// ConfigEntry.Original and the spawn refuses it as written — and the
// normalized suffix for the stored spelling.
func workerEnvRawName(raw, stored string) string {
	if name, ok := strings.CutPrefix(raw, "worker.env."); ok {
		return name
	}
	name, _ := core.WorkerEnvNameFromKey(stored)
	return name
}
