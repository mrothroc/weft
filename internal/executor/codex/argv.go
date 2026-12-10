package codex

import (
	"encoding/json"
	"fmt"
	"strconv"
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
		goCache, _ := json.Marshal(spec.caches.goBuild)
		lintCache, _ := json.Marshal(spec.caches.lint)
		args = append(args, "-c", "shell_environment_policy.set.GOCACHE="+string(goCache),
			"-c", "shell_environment_policy.set.GOLANGCI_LINT_CACHE="+string(lintCache))
	}
	if spec.json {
		args = append(args, "--json")
	}
	return append(args, "-")
}
