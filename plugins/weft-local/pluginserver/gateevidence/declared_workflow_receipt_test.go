//go:build unix

package gateevidence_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	verifygate "wefthq.dev/weft/plugins/weft-local/gates/verification"
)

func TestDeclaredVerificationWorkflowReceipt(t *testing.T) {
	runEvidenceEnvironment(t)
	run, err := runEvidenceManagedWithSource(t, "adhoc", "verification", "", true, func(root string) {
		runEvidenceWrite(t, root, ".weft/verification.yaml", "verification: {commands: [[/bin/test, -s, result/answer.txt]]}\n")
	})
	if err != nil || !run.complete.Success || run.complete.WorkspaceResultRef == nil || len(run.complete.GateResults) != 1 {
		t.Fatalf("terminal result lost gate evidence: %+v, %v", run.complete, err)
	}
	raw, err := json.Marshal(daemonproto.TaskAdhocCommand{Result: &run.complete})
	if err != nil {
		t.Fatal(err)
	}
	command, err := daemonproto.DecodeTaskAdhocCommand(raw)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := verifygate.DecodeReceipt(command.Result.GateResults[0].Evidence)
	if err != nil || receipt.ResultRef != *run.complete.WorkspaceResultRef ||
		len(receipt.Commands) != 1 || len(receipt.Commands[0].Argv) != 3 || receipt.Commands[0].Argv[2] != "result/answer.txt" {
		t.Fatalf("terminal codec lost verified command or identity: %+v, %v", receipt, err)
	}
}

func TestVerificationEnvironmentPlacements(t *testing.T) {
	runEvidenceEnvironment(t)
	for _, placement := range []string{"adhoc", "pool"} {
		t.Run(placement, func(t *testing.T) {
			for _, value := range []string{"", "sentinel-value"} {
				t.Setenv("GOTMPDIR", value)
				run, err := runEvidenceManagedWithSource(t, placement, "verification", "", true, func(root string) {
					runEvidenceWrite(t, root, ".weft/verification.yaml", "verification: {commands: [[/bin/test, -s, result/answer.txt]], environment: {required: [GOTMPDIR]}}\n")
				})
				if len(run.evaluations) != 1 {
					t.Fatalf("missing evaluation: %v %+v", err, run.result)
				}
				if value == "" {
					if run.complete.Success || !strings.Contains(run.evaluations[0].GateReason, "GOTMPDIR") || len(run.result.Evidence) != 0 || len(run.result.Violations) != 1 || run.result.Violations[0].Type != "missing_env" || !strings.Contains(run.result.Violations[0].Description, "GOTMPDIR") {
						t.Fatalf("missing refusal: %v %+v", err, run.result)
					}
					continue
				}
				reason := run.evaluations[0].GateReason
				if err != nil || !run.complete.Success || len(run.complete.GateResults) != 1 || !strings.Contains(reason, "GOTMPDIR") || len(reason) > 512 {
					t.Fatalf("missing qualified pass: %v %q", err, reason)
				}
				raw, err := json.Marshal(daemonproto.TaskAdhocCommand{Result: &run.complete})
				if err != nil || strings.Contains(string(raw)+reason, value) {
					t.Fatalf("unsafe completion: %v", err)
				}
				command, err := daemonproto.DecodeTaskAdhocCommand(raw)
				if err != nil {
					t.Fatal(err)
				}
				receipt, err := verifygate.DecodeReceipt(command.Result.GateResults[0].Evidence)
				if err != nil || receipt.Version != 2 || receipt.ResultRef != *run.complete.WorkspaceResultRef {
					t.Fatalf("receipt: %+v %v", receipt, err)
				}
			}
		})
	}
}
