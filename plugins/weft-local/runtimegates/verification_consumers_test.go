package runtimegates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/plugins/weft-local/gates/verification"
)

func TestVerificationConsumerVerdicts(t *testing.T) {
	root, input := verificationPolicyFixture(t)
	writeVerificationFixturePolicy(t, root, ".weft/process.yaml", `process: {name: fixture}
initial: work
states: [{name: work}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: work, to: [done]}]
verification:
  test_timeout: 1m
  binary_consumers: {build: ['false'], rules: [{paths: [src/], package: ./b, min_remaining: 1s}]}
`)
	gitfixture.Run(t, root, "add", ".weft/process.yaml")
	gitfixture.Run(t, root, "commit", "-m", "policy")
	head := gitfixture.Run(t, root, "rev-parse", "HEAD")
	input.WorkspaceSnapshot.ResultRef.BaseCommit = head
	input.WorkspaceSnapshot.ResultRef.HeadCommit = head
	r := NewVerificationGateRunner(root)
	gr, err := r.RunLocal(t.Context(), "verification", gate.StageOutput{Data: input})
	if err != nil || !gr.IsEvaluatedPass() || !strings.Contains(string(gr.Evidence), "path_not_matched") {
		t.Fatal(gr, err)
	}
	cr, _, err := r.AsLocalGateFunc()(t.Context(), "verification", input)
	if err != nil || !cr.Passed || !strings.Contains(string(cr.Evidence), "path_not_matched") {
		t.Fatal(cr, err)
	}
	if _, err := verification.DecodeReceipt(gr.Evidence); err == nil {
		t.Fatal("consumer report accepted as receipt")
	}

	// A matching delta now exercises rejection on both runtime surfaces.
	for _, file := range []string{"src/data", "b/b.go"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0700); err != nil {
			t.Fatal(err)
		}
		writeVerificationFixturePolicy(t, root, file, "package b\n")
	}
	gitfixture.Run(t, root, "add", "src", "b")
	gitfixture.Run(t, root, "commit", "-m", "exercise consumer")
	input.WorkspaceSnapshot.ResultRef.HeadCommit = gitfixture.Run(t, root, "rev-parse", "HEAD")
	input.Artifact = nil
	gr, err = r.RunLocal(t.Context(), "verification", gate.StageOutput{Data: input})
	if err != nil || gr.Passed || len(gr.Evidence) != 0 || !strings.Contains(gr.Reason, "consumer_build_failed") {
		t.Fatal(gr, err)
	}
	cr, _, err = r.AsLocalGateFunc()(t.Context(), "verification", input)
	if err != nil || cr.Passed || len(cr.Evidence) != 0 || !strings.Contains(cr.Reason, "consumer_build_failed") {
		t.Fatal(cr, err)
	}
}
