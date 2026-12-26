package codex

import (
	"encoding/json"
	"fmt"
	"strconv"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

const defaultSandbox = "workspace-write"

func resolveSandbox(sandbox string) (string, error) {
	switch sandbox {
	case "":
		return defaultSandbox, nil
	case "read-only", defaultSandbox, "danger-full-access":
		return sandbox, nil
	default:
		return "", fmt.Errorf("unsupported codex sandbox %q", sandbox)
	}
}

type codexArgs struct {
	sandbox, model, workDir, effort, resumeID string
	json                                      bool
	workspace                                 workspaceOverrides
	caches                                    *launchCachePaths
}

func buildCodexArgs(spec codexArgs) []string {
	args := []string{"exec"}
	if spec.resumeID != "" {
		args = append(args, "resume", spec.resumeID)
	}
	args = append(args, "-c", `approval_policy="never"`)
	args = append(args, "-c", "sandbox_mode="+strconv.Quote(spec.sandbox))
	if spec.model != "" {
		args = append(args, "-m", spec.model)
	}
	if spec.workDir != "" && spec.resumeID == "" {
		args = append(args, "-C", spec.workDir)
	}
	if spec.effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(spec.effort))
	}
	args = spec.workspace.appendTo(args)
	if spec.caches != nil {
		set := func(key, value string) {
			encoded, _ := json.Marshal(value)
			args = append(args, "-c", "shell_environment_policy.set."+key+"="+string(encoded))
		}
		set("GOCACHE", spec.caches.goBuild)
		set("GOLANGCI_LINT_CACHE", spec.caches.lint)
		// Replace both implicit temporary roots with the verified per-turn leaf.
		args = append(args, "-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true")
		set("TMPDIR", spec.caches.temp)
		set("GOTMPDIR", spec.caches.temp)
		set(runtimepath.Env, spec.caches.runtimeRoot)
	}
	if spec.json {
		args = append(args, "--json")
	}
	return append(args, "-")
}
