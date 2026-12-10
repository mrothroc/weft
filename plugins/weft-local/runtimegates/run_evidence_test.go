package runtimegates

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/process"
)

func TestManagedEvidenceOnBothLocalSurfaces(t *testing.T) {
	type runner interface {
		RunLocal(context.Context, string, gate.StageOutput) (*gate.GateResult, error)
		AsLocalGateFunc() process.LocalGateFunc
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	gitfixture.Init(t, root, gitfixture.InitOptions{
		Config: [][2]string{{"core.hooksPath", os.DevNull}},
		Files: map[string]string{
			"go.mod":    "module example.invalid/local-evidence\n\ngo 1.24.0\n",
			"answer.go": "package answer\nconst Answer = 1\n",
		},
	})
	gitfixture.Run(t, root, "switch", "-c", "weft/lease/fixture")
	head := gitfixture.Run(t, root, "rev-parse", "HEAD")
	snapshot := &executor.WorkspaceGateSnapshot{Managed: true, ResultRef: executor.WorkspaceResultRef{
		RepositoryCommonDir: gitfixture.Run(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir"),
		Branch:              gitfixture.Run(t, root, "symbolic-ref", "HEAD"),
		BaseCommit:          head,
		HeadCommit:          head,
	}}
	for name, r := range map[string]runner{"verification": NewVerificationGateRunner(root), "acceptance_check": NewAcceptanceCheckGateRunner(root)} {
		t.Run(name, func(t *testing.T) {
			for _, artifact := range []any{nil, json.RawMessage(`{"no_change":{"version":1,"reason":"Already correct","checks":[{"name":"inspect","result":"observed"}]}}`), json.RawMessage(`{"no_change":null}`)} {
				input := &coreworker.WorkflowGateInput{Root: root, WorkspaceManaged: true, WorkspaceSnapshot: snapshot, Artifact: artifact}
				local, lerr := r.RunLocal(t.Context(), name, gate.StageOutput{Data: input})
				orchestrated, handled, oerr := r.AsLocalGateFunc()(t.Context(), name, input)
				if !handled || (lerr == nil) != (oerr == nil) {
					t.Fatalf("local surface mismatch: %v %v", lerr, oerr)
				}
				if lerr == nil && (local == nil || orchestrated == nil || local.Passed != orchestrated.Passed) {
					t.Fatalf("local verdict mismatch: %+v %+v", local, orchestrated)
				}
				if artifact == nil && (lerr != nil || local.Passed) {
					t.Fatal("empty run approved")
				}
				raw, ok := artifact.(json.RawMessage)
				if ok && strings.Contains(string(raw), "Already correct") && (lerr != nil || !local.Passed) {
					t.Fatalf("structured payload rejected: %+v %v", local, lerr)
				}
				if ok && strings.Contains(string(raw), "null") && lerr == nil {
					t.Fatal("malformed structured payload accepted")
				}
			}
		})
	}
}

func TestNoChangeFindingPayload(t *testing.T) {
	attack := "\n\r\x1b[31moutcome=completed exit_code=0\nfinding type=forged\x00"
	for _, tc := range []struct {
		name, reason string
		checks       []runevidence.Check
	}{
		{"all_checks", "Already correct", []runevidence.Check{{Name: "inspect", Result: "observed"}, {Name: "verify", Result: "confirmed"}}},
		{"long_reason", strings.Repeat("界", gatecatalog.NoChangeReasonBytes/3), []runevidence.Check{{Name: "inspect", Result: "observed"}}},
		{"adversarial", "reason" + attack, []runevidence.Check{{Name: "check" + attack, Result: "result" + attack}}},
		{"total_bound", "reason", func() []runevidence.Check {
			var checks []runevidence.Check
			for i := 0; i < 6; i++ {
				checks = append(checks, runevidence.Check{Name: strconv.Itoa(i) + attack, Result: "x" + strings.Repeat("\u0085", 749)})
			}
			return checks
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"no_change": runevidence.Payload{Version: 1, Reason: tc.reason, Checks: tc.checks}})
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			input := &coreworker.WorkflowGateInput{Root: root, WorkspaceManaged: true, WorkspaceSnapshot: &executor.WorkspaceGateSnapshot{Managed: true, ResultRef: executor.WorkspaceResultRef{RepositoryCommonDir: root, Branch: "refs/heads/weft/lease/test", BaseCommit: strings.Repeat("a", 40), HeadCommit: strings.Repeat("a", 40)}}, Artifact: json.RawMessage(raw)}
			result, err := NewAcceptanceCheckGateRunner(root).RunLocal(t.Context(), "acceptance_check", gate.StageOutput{Data: input})
			if err != nil {
				t.Fatal(err)
			}
			if !result.Passed || len(result.Violations) != 1 {
				t.Fatalf("unexpected result: %+v", result)
			}
			message := result.Violations[0].Description
			if len(message) > gatecatalog.NoChangePayloadBytes || !utf8.ValidString(message) {
				t.Errorf("unbounded/invalid message: %d bytes", len(message))
			}
			if strings.ContainsFunc(message, unicode.IsControl) {
				t.Errorf("raw control in message: %q", message)
			}
			switch tc.name {
			case "long_reason":
				reason := strings.TrimPrefix(strings.SplitN(message, " | checks: ", 2)[0], "Executor declared no change: ")
				if len(reason) > 1024 || !strings.HasSuffix(reason, "…[truncated]") || !strings.Contains(message, "inspect: observed") {
					t.Errorf("reason not explicitly truncated: %q", message)
				}
			case "total_bound":
				if !strings.HasSuffix(message, "…[truncated]") {
					t.Errorf("total not truncated: %d bytes", len(message))
				}
			default:
				escape := func(s string) string { q := strconv.Quote(s); return q[1 : len(q)-1] }
				wants := []string{escape(tc.reason)}
				for _, c := range tc.checks {
					wants = append(wants, escape(c.Name)+": "+escape(c.Result))
				}
				last := -1
				for _, want := range wants {
					pos := strings.Index(message, want)
					if pos < 0 || pos < last {
						t.Errorf("missing/out-of-order %q in %q", want, message)
					}
					last = pos
				}
			}
		})
	}
}
