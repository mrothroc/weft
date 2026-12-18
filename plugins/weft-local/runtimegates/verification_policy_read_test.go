package runtimegates

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
	coreworker "wefthq.dev/weft/core/worker"
)

func TestManagedVerificationPolicyReadWithCollector(t *testing.T) {
	for _, name := range []string{"undeclared", "declared"} {
		t.Run(name, func(t *testing.T) {
			root, input := verificationPolicyFixture(t)
			if name == "declared" {
				writeVerificationFixturePolicy(t, root, ".weft/verification.yaml", "verification: {commands: [[/bin/test, -s, answer.go]]}\n")
				gitfixture.Run(t, root, "add", ".weft/verification.yaml")
				gitfixture.Run(t, root, "commit", "-m", "declare verification")
				head := gitfixture.Run(t, root, "rev-parse", "HEAD")
				input.WorkspaceSnapshot.ResultRef.BaseCommit = head
				input.WorkspaceSnapshot.ResultRef.HeadCommit = head
			}

			// Exercise the observed path without requiring a native host census.
			// Both policy reads and the ordered command must be joined.
			ctx := executor.WithAttemptDrain(t.Context())
			ctx = execproc.WithProcessEvidenceCollector(ctx, executor.AttemptDrainFromContext(ctx))
			ctx = execproc.WithProcessIdentityProbe(ctx, policyProbe{})
			result, err := NewVerificationGateRunner(root).RunLocal(ctx, "verification", gate.StageOutput{Data: input})
			if err != nil || result == nil || !result.IsEvaluatedPass() {
				t.Fatalf("managed verification must produce an evaluated pass: %+v, %v", result, err)
			}
			drain := executor.AttemptDrainFromContext(ctx)
			if drain.Unknown() || len(drain.Snapshot().Evidence) == 0 {
				t.Fatal("no confirmed process drain")
			}
			if (len(result.Evidence) != 0) != (name == "declared") {
				t.Fatalf("unexpected declared verification evidence: %s", result.Evidence)
			}
		})
	}
}

func TestManagedVerificationRefusesUnboundPolicy(t *testing.T) {
	const path = ".weft/verification.yaml"
	root, input := verificationPolicyFixture(t)
	writeVerificationFixturePolicy(t, root, path, "verification: {commands: [[/usr/bin/touch, ran]]}\n")
	runner := NewVerificationGateRunner(root)
	for _, head := range []string{input.WorkspaceSnapshot.ResultRef.HeadCommit, strings.Repeat("a", 40)} {
		input.WorkspaceSnapshot.ResultRef.BaseCommit = head
		input.WorkspaceSnapshot.ResultRef.HeadCommit = head
		result, err := runner.RunLocal(t.Context(), "verification", gate.StageOutput{Data: input})
		if err != nil || result == nil || result.Passed || len(result.Evidence) != 0 ||
			len(result.Violations) != 1 || result.Violations[0].Type != "verification_policy_binding" ||
			!strings.Contains(result.Reason, path) || !strings.Contains(result.Reason, head) {
			t.Fatalf("expected named policy binding refusal: %+v, %v", result, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unbound command ran: %v", err)
	}
}

func TestManagedVerificationRunsUnboundLegacyPolicyWithoutReceipt(t *testing.T) {
	for _, name := range []string{"uncommitted policy", "missing head", "different checkout"} {
		t.Run(name, func(t *testing.T) {
			root, input := verificationPolicyFixture(t)
			writeVerificationFixturePolicy(t, root, ".weft/process.yaml", `process: {name: fixture}
initial: work
states: [{name: work}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: work, to: [done]}]
verification: {commands: [[/usr/bin/touch, ran]]}
`)
			ref := &input.WorkspaceSnapshot.ResultRef
			switch name {
			case "missing head":
				ref.HeadCommit = strings.Repeat("a", 40)
				ref.BaseCommit = ref.HeadCommit
			case "different checkout":
				gitfixture.Run(t, root, "add", ".weft/process.yaml")
				gitfixture.Run(t, root, "commit", "-m", "declare verification")
				ref.HeadCommit = gitfixture.Run(t, root, "rev-parse", "HEAD")
				ref.BaseCommit = ref.HeadCommit
				gitfixture.Run(t, root, "switch", "-c", "different-checkout")
			}
			result, err := NewVerificationGateRunner(root).RunLocal(t.Context(), "verification", gate.StageOutput{Data: input})
			if err != nil || result == nil || !result.IsEvaluatedPass() || len(result.Violations) != 0 || len(result.Evidence) != 0 {
				t.Fatalf("expected unbound legacy commands to pass without a receipt or refusal: %+v, %v", result, err)
			}
			if _, err := os.Stat(filepath.Join(root, "ran")); err != nil {
				t.Fatalf("legacy command did not run: %v", err)
			}
		})
	}
}

func verificationPolicyFixture(t *testing.T) (string, coreworker.WorkflowGateInput) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GOWORK", "off")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitfixture.Init(t, root, gitfixture.InitOptions{
		Config: [][2]string{{"core.hooksPath", os.DevNull}},
		Files: map[string]string{
			"go.mod":    "module example.invalid/verification\n\ngo 1.24.0\n",
			"answer.go": "package answer\nconst Answer = 1\n",
		},
	})
	gitfixture.Run(t, root, "switch", "-c", "weft/lease/fixture")
	head := gitfixture.Run(t, root, "rev-parse", "HEAD")
	return root, coreworker.WorkflowGateInput{
		Root: root, WorkspaceManaged: true,
		WorkspaceSnapshot: &executor.WorkspaceGateSnapshot{Managed: true, ResultRef: executor.WorkspaceResultRef{
			RepositoryCommonDir: gitfixture.Run(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir"),
			Branch:              gitfixture.Run(t, root, "symbolic-ref", "HEAD"),
			BaseCommit:          head,
			HeadCommit:          head,
		}},
		Artifact: json.RawMessage(`{"no_change":{"version":1,"reason":"Already correct","checks":[{"name":"inspect","result":"observed"}]}}`),
	}
}

func writeVerificationFixturePolicy(t *testing.T, root, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0600); err != nil { // #nosec G703 -- fixed paths in t.TempDir.
		t.Fatal(err)
	}
}

type policyProbe struct{}

func (policyProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, nil
}
func (policyProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) { return nil, nil }
