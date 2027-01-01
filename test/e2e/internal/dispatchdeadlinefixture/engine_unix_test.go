//go:build unix

package dispatchdeadlinefixture

import (
	"slices"
	"testing"
)

func TestManagedCodexFixtureArgs(t *testing.T) {
	const runtimeRoot = "/fixture/runtime"
	const tempDir = runtimeRoot + "/codex-engine-tmp/weft-engine-123/tmp"
	const goCache = runtimeRoot + "/codex-go-build"
	const lintCache = tempDir + "/golangci-lint"
	const cwd, host = "/fixture/worktree", "/fixture/driver"
	valid := []string{
		"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "deadline-fixture-model", "-C", cwd,
		"-c", `sandbox_workspace_write.writable_roots=["/fixture/git/worktrees/tree","` + goCache + `","` + lintCache + `","` + tempDir + `","` + runtimeRoot + `/maintenance"]`,
		"-c", `mcp_servers.weft.command="` + host + `"`, "-c", `mcp_servers.weft.args=["mcp","--docs-only"]`,
		"-c", `shell_environment_policy.set.GOCACHE="` + goCache + `"`, "-c", `shell_environment_policy.set.GOLANGCI_LINT_CACHE="` + lintCache + `"`,
		"-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true",
		"-c", `shell_environment_policy.set.TMPDIR="` + tempDir + `"`, "-c", `shell_environment_policy.set.GOTMPDIR="` + tempDir + `"`, "-c", `shell_environment_policy.set.WEFT_RUNTIME_DIR="` + runtimeRoot + `"`,
		"--json", "-",
	}
	if err := checkEngineArgs(valid, cwd, host, runtimeRoot, tempDir); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func([]string) []string
	}{
		{"missing cache pairs", func(a []string) []string { return slices.Delete(a, 15, 19) }},
		{"extra cache pair", func(a []string) []string { return slices.Insert(a, 19, a[15:17]...) }},
		{"reordered cache pairs", func(a []string) []string { a[16], a[18] = a[18], a[16]; return a }},
		{"wrong Go cache", func(a []string) []string { a[16] = `shell_environment_policy.set.GOCACHE="/fixture/other"`; return a }},
		{"other launch's lint cache", func(a []string) []string {
			a[18] = `shell_environment_policy.set.GOLANGCI_LINT_CACHE="/fixture/runtime/codex-engine-tmp/weft-engine-other/tmp/golangci-lint"`
			return a
		}},
		{"missing Go cache grant", func(a []string) []string {
			a[10] = `sandbox_workspace_write.writable_roots=["/fixture/git/worktrees/tree","` + lintCache + `","` + tempDir + `","` + runtimeRoot + `/maintenance"]`
			return a
		}},
		{"missing lint cache grant", func(a []string) []string {
			a[10] = `sandbox_workspace_write.writable_roots=["/fixture/git/worktrees/tree","` + goCache + `"]`
			return a
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkEngineArgs(tc.edit(slices.Clone(valid)), cwd, host, runtimeRoot, tempDir); err == nil {
				t.Fatal("accepted unexpected Codex argv")
			}
		})
	}
	if err := checkEngineArgs(valid, cwd, host, runtimeRoot, "/fixture/other/tmp"); err == nil {
		t.Fatal("accepted temp outside the runtime allocation")
	}
}
