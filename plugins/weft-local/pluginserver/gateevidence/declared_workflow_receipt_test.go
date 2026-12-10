//go:build unix

package gateevidence_test

import (
	"encoding/json"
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
