package runtimegates

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

func TestManagedVerificationBaseComparison(t *testing.T) {
	root, input := verificationPolicyFixture(t)
	input.Artifact = nil
	ref := &input.WorkspaceSnapshot.ResultRef
	commit := func(file, content string) string {
		t.Helper()
		writeVerificationFixturePolicy(t, root, file, content)
		gitfixture.Run(t, root, "add", file)
		gitfixture.Run(t, root, "commit", "-m", "fixture")
		return gitfixture.Run(t, root, "rev-parse", "HEAD")
	}
	ref.BaseCommit = commit("base_test.go", `package answer
import ("testing"; "strings")
func TestNoise(t *testing.T) { t.Log(strings.Repeat("noise",2000)) }
func TestShared(t *testing.T) { t.Fatal("existing failure") }
`)
	ref.HeadCommit = commit("answer.go", "package answer\nconst Answer = 2\n")
	runner := NewVerificationGateRunner(root)
	run := func() *gate.GateResult {
		t.Helper()
		result, err := runner.RunLocal(t.Context(), "verification", gate.StageOutput{Data: input})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := run()
	if !result.Passed || result.NotApplicable || !result.EvaluationSkipped || len(result.Evidence) != 0 || !strings.Contains(result.Reason, "degraded") || !strings.Contains(result.Reason, "TestShared") {
		t.Fatalf("expected degraded pass: %+v", result)
	}
	local, handled, err := runner.AsLocalGateFunc()(t.Context(), "verification", input)
	if err != nil || !handled || !local.Passed || !local.EvaluationSkipped || len(local.Evidence) != 0 || !strings.Contains(local.Reason, "degraded") {
		t.Fatalf("local result %+v, %v", local, err)
	}

	ref.HeadCommit = commit("new_test.go", `package answer
import ("testing"; "strings")
func TestOne(t *testing.T) { t.Log(strings.Repeat("noise",2000)); t.Fatal("wanted one") }
func TestTwo(t *testing.T) { t.Fatal("wanted two",strings.Repeat("世",3000)) }
`)
	result = run()
	fix, _, other, _ := (&workflow.Provider{}).Partition("verification", result.Violations, result.Annotations)
	if result.Passed || len(fix) != 2 || len(other) != 0 {
		t.Fatalf("unexpected rejection %+v", result)
	}
	for _, v := range fix {
		if len(v.Description) > 2400 || !utf8.ValidString(v.Description) {
			t.Fatalf("invalid detail length or encoding: %d", len(v.Description))
		}
	}
	wire, err := json.Marshal(map[string]any{"revision": executor.RevisionSpecFields(1, "verification", fix, nil)})
	if err != nil {
		t.Fatal(err)
	}
	var quest iexecutor.Quest
	if err := json.Unmarshal(wire, &quest); err != nil {
		t.Fatal(err)
	}
	feedback := cliexec.RenderFeedbackData(&quest)
	for _, part := range []string{"TestOne", "new_test.go:3: wanted one", "TestTwo", "new_test.go:4: wanted two", "(truncated)"} {
		if !strings.Contains(feedback, part) {
			t.Errorf("missing %q in %s", part, feedback)
		}
	}
	if strings.Contains(feedback, "TestShared") || strings.Contains(feedback, "existing failure") || strings.Contains(feedback, "noise") {
		t.Fatal("irrelevant output in revision")
	}
}
