package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// targetSelftest uses the actual Makefile and tools in a private repository.
// Its baseline includes current uncommitted inputs, never just the HEAD tree.
func targetSelftest(ctx context.Context, source string, out io.Writer) error {
	source, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	saved, err := captureSource(ctx, source, []string{":(exclude)*"})
	if err != nil {
		return err
	}
	owner, err := os.MkdirTemp("", "weft_generated_target_selftest_")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(owner); err != nil {
			_, _ = fmt.Fprintf(out, "WARNING: target selftest cleanup: %v\n", err)
		}
	}()
	owner, err = filepath.EvalSymlinks(owner)
	if err != nil {
		return err
	}
	root := filepath.Join(owner, "tree")
	if err := copyInputs(root, saved.inputs); err != nil {
		return err
	}
	if err := prepareGit(ctx, root, saved); err != nil {
		return err
	}
	env, err := targetFixtureEnvironment(ctx, root, owner)
	if err != nil {
		return err
	}
	run := func(argv ...string) (int, string) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // Fixed build and Git commands, with literal argv in the private fixture.
		cmd.Dir = root
		cmd.Env = env
		b, err := cmd.CombinedOutput()
		rc := 0
		if err != nil {
			rc = 2
			if exit, ok := err.(*exec.ExitError); ok {
				rc = exit.ExitCode()
			}
		}
		return rc, string(b)
	}
	must := func(argv ...string) error {
		rc, log := run(argv...)
		if rc != 0 {
			return fmt.Errorf("fixture %v rc=%d: %s", argv, rc, log)
		}
		return nil
	}
	if err := addSelftestRegion(root); err != nil {
		return err
	}
	if err := must("git", "add", "-A"); err != nil {
		return err
	}
	// Generation here intentionally writes only the disposable baseline. The
	// assertion subprocesses below always invoke the real verification target.
	_, _ = fmt.Fprintln(out, "target selftest: prepare generated baseline in private repository")
	if err := must(makeExecutable(), "-j1", "generate"); err != nil {
		return err
	}
	if err := must("git", "add", "-A"); err != nil {
		return err
	}
	if err := must("git", "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "generated selftest baseline"); err != nil {
		return err
	}
	working := []targetArm{
		{name: "m0-native-hand-edit", path: "internal/daemon/escalation/m0_coverage_sites_generated.go", expectedPath: "internal/daemon/escalation/m0_coverage_sites_generated.go", need: "WORKTREE_GENERATED_MISMATCH", forbid: "COMMITTED_GENERATED_DRIFT"},
		{name: "m0-provider-hand-edit", path: "plugins/weft-local/internal/storage/sqlite/m0_coverage_sites_generated.go", expectedPath: "plugins/weft-local/internal/storage/sqlite/m0_coverage_sites_generated.go", need: "WORKTREE_GENERATED_MISMATCH", forbid: "COMMITTED_GENERATED_DRIFT"},
		{name: "edited-artifact", path: "internal/mcp/docs/plugin-environment-and-transport.md", expectedPath: "internal/mcp/docs/plugin-environment-and-transport.md", need: "WORKTREE_GENERATED_MISMATCH", forbid: "COMMITTED_GENERATED_DRIFT"},
		{name: "registered-region", path: "docs/verify-generated-selftest-region.md", expectedPath: "docs/verify-generated-selftest-region.md", need: "WORKTREE_GENERATED_MISMATCH", forbid: "COMMITTED_GENERATED_DRIFT"},
	}
	input := []targetArm{
		{name: "edited-input", path: "docs/plugins/environment-and-transport.md", expectedPath: "internal/mcp/docs/plugin-environment-and-transport.md", need: "COMMITTED_GENERATED_DRIFT"},
	}
	for _, group := range [][]targetArm{working, input} {
		edits, err := applyTargetEdits(root, group)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "target selftest arms %s: make verify-generated\n", targetArmNames(group))
		rc, log := run(makeExecutable(), "--no-print-directory", "verify-generated")
		_, _ = fmt.Fprintf(out, "%starget exit=%d\n", log, rc)
		if err := checkTargetBytes(edits, out); err != nil {
			return err
		}
		if err := targetGroupVerdict(rc, log, group); err != nil {
			return err
		}
		if err := restoreTargetEdits(edits, out); err != nil {
			return err
		}
		// Both groups start from the exact committed baseline. No later arm
		// depends on generator output or state left by an earlier mutation.
		if err := must("git", "diff", "--quiet", "HEAD", "--"); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintln(out, "target selftest arm restored-green: make verify-generated")
	rc, log := run(makeExecutable(), "--no-print-directory", "verify-generated")
	_, _ = fmt.Fprintf(out, "%starget exit=%d\n", log, rc)
	if err := targetVerdict(rc, log, "", "", ""); err != nil {
		return fmt.Errorf("restored-green: %w", err)
	}

	_, _ = fmt.Fprintln(out, "verify-generated target selftest: OK (real target, working bytes, generator input and registry-derived coverage)")
	return nil
}

func targetVerdict(rc int, log, need, path, forbid string) error {
	if need == "" {
		if rc != 0 || !strings.Contains(log, "verify-generated: OK (") {
			return fmt.Errorf("clean tree refused or target did not evaluate: rc=%d", rc)
		}
		return nil
	}
	if rc == 0 || !strings.Contains(log, need) || !strings.Contains(log, fmt.Sprintf("%q", path)) {
		return fmt.Errorf("mutation accepted or expected %s naming %q absent: rc=%d", need, path, rc)
	}
	if forbid != "" && strings.Contains(log, forbid) {
		return fmt.Errorf("unexpected comparison %s", forbid)
	}
	return nil
}
func addSelftestRegion(root string) error {
	registry := filepath.Join(root, ".weft/doc-generators.yaml")
	data, err := os.ReadFile(registry)
	if err != nil {
		return err
	}
	data = append(data, []byte("\n  verify-generated-selftest-region:\n    command: [sh, tools/verify-generated/selftest-region.sh]\n    target: docs/verify-generated-selftest-region.md\n    timeout: 5s\n")...)
	files := map[string][]byte{
		".weft/doc-generators.yaml":                 data,
		"tools/verify-generated/selftest-region.sh": []byte("printf 'selftest canonical region\\n'\n"),
		"docs/verify-generated-selftest-region.md":  []byte("# Target selftest\n\n<!-- weft:generated id=verify-generated-selftest-region -->\nselftest canonical region\n<!-- /weft:generated id=verify-generated-selftest-region -->\n"),
	}
	for path, data := range files {
		if err := os.WriteFile(filepath.Join(root, path), data, 0644); err != nil {
			return err
		}
	}
	return nil
}
func targetFixtureEnvironment(ctx context.Context, root, owner string) ([]string, error) {
	// Preserve controlled Go caches across the isolated HOME, so changing HOME
	// neither downloads a second module cache nor loses the pinned toolchain.
	cmd := exec.CommandContext(ctx, "go", "env", "GOPATH", "GOMODCACHE", "GOCACHE")
	b, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	values := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(values) != 3 {
		return nil, fmt.Errorf("invalid Go cache environment")
	}
	env, err := generationEnvironment(root, filepath.Join(owner, "bin"))
	if err != nil {
		return nil, err
	}
	for i, key := range []string{"GOPATH", "GOMODCACHE", "GOCACHE"} {
		env = append(env, key+"="+values[i])
	}
	home := filepath.Join(owner, "home")
	if err := os.MkdirAll(home, 0755); err != nil {
		return nil, err
	}
	return append(env, "HOME="+home, "WEFT_RUNTIME_DIR="+filepath.Join(owner, "runtime")), nil
}
