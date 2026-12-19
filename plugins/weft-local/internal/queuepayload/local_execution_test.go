package queuepayload

import (
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestLocalExecutionLease(t *testing.T) {
	const base = `process: {name: pipeline}
initial: work
states: [{name: work, executor_action: compose}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: work, to: [done]}]
`
	engine := "local"
	spec := Spec{RequiredEngine: "baseline", Contract: executor.TaskContract{ExecutionSettingsVersion: 2}, Workflow: &executor.WorkflowSpec{
		ProcessYAML: base, StageOverrides: process.StageOverrides{"work": {Engine: &engine}},
	}}
	raw, err := EncodeQueuePayload(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := queuepayloadspec.Validate(raw); err != nil {
		t.Fatal(err)
	}
	rec := &sqlite.QueueLeaseRecord{Run: poolidentity.Binding("token", "7"), LeaseToken: "token", LeaseGeneration: "7", RawPayload: raw}
	lease, err := DecodeQueueLease(rec)
	if err != nil {
		t.Fatal(err)
	}
	def, err := lease.Workflow.EffectiveDefinition()
	if err != nil || lease.Workflow.ProcessYAML != base || def.States["work"].Execution == nil || def.States["work"].Execution.Engine != "local" {
		t.Fatalf("lease lost settings or source: %v", err)
	}
	spec.Contract.ExecutionSettingsVersion = 1
	raw, err = EncodeQueuePayload(spec)
	if err != nil {
		t.Fatal(err)
	}
	if queuepayloadspec.Validate(raw) == nil {
		t.Fatal("accepted patch with legacy version")
	}
	rec.RawPayload = []byte(`{"workflow":{"stage_overrides":{"work":{"gate_bindings":[]}}}}`)
	if _, err := DecodeQueueLease(rec); err == nil {
		t.Fatal("malformed workflow interpreted as flat task")
	}
}
