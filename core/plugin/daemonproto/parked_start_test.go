package daemonproto

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestContinuationWorkerNegotiation(t *testing.T) {
	l := promotedLeaseFixture()
	l.Run.PredecessorRunID = "source"
	raw, _ := json.Marshal(l)
	if _, err := DecodeWorkerLease(raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "parked_start") || l.ValidateContinuation(false) != nil || l.ValidateContinuation(true) == nil {
		t.Fatal("invalid legacy selection")
	}
	raw = append(raw[:len(raw)-1], `,"parked_start":{"version":1,"kind":"ordinary"}}`...)
	var frame map[string]json.RawMessage
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	keys := strings.Fields("contract lease_generation lease_timeout lease_token parked_start run_binding run_contract_version task_id task_spec")
	if !slices.Equal(slices.Sorted(maps.Keys(frame)), keys) {
		t.Fatal("negotiated key drift", slices.Sorted(maps.Keys(frame)))
	}
	delete(frame, "parked_start")
	legacy, _ := json.Marshal(l)
	var old map[string]json.RawMessage
	if err := json.Unmarshal(legacy, &old); err != nil || !slices.Equal(slices.Sorted(maps.Keys(frame)), slices.Sorted(maps.Keys(old))) {
		t.Fatal("legacy key drift")
	}
	ordinary, err := DecodeWorkerLease(raw)
	if err != nil || ordinary.ValidateContinuation(true) != nil || ordinary.ValidateContinuation(false) == nil || ordinary.ToTaskLease().ParkedStart != nil {
		t.Fatal("ordinary selection mismatch", err)
	}
	for _, marker := range []string{"null", `{"version":1,"kind":"ordinary","start":null}`, `{"version":2,"kind":"ordinary"}`, `{"version":1,"kind":"parked"}`, `{"version":1,"kind":"other"}`} {
		bad := strings.Replace(string(raw), `{"version":1,"kind":"ordinary"}`, marker, 1)
		if _, err := DecodeWorkerLease([]byte(bad)); err == nil {
			t.Fatal("accepted", marker)
		}
	}
	ordinary.Run.PredecessorRunID = ""
	if ordinary.ValidateContinuation(true) == nil {
		t.Fatal("accepted misplaced marker")
	}
}
func TestPoolParkedImport(t *testing.T) {
	l := promotedLeaseFixture()
	l.Run.PredecessorRunID = "source"
	p := WorkerRunStateParams{WorkerExecutionBinding: WorkerExecutionBinding{RunContractVersion: 1, Run: &l.Run, ExecutionID: "exec", Lease: &l.Run.Lease}, Version: 1, Operation: "import_parked", Digest: strings.Repeat("a", 64)}
	raw, _ := json.Marshal(p)
	if _, err := DecodeWorkerRunStateParams(raw); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(string(raw), "import_parked", "import", 1),
		strings.Replace(string(raw), p.Digest, strings.Repeat("A", 64), 1),
		strings.Replace(string(raw), `"source"`, `""`, 1),
		`{"mutation":null,` + string(raw[1:]),
		`{"scope":{},` + string(raw[1:]),
	} {
		if _, err := DecodeWorkerRunStateParams([]byte(bad)); err == nil {
			t.Fatal("accepted invalid import", bad)
		}
	}
	result := WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Operation: p.Operation, Receipt: &executor.RunStateReceipt{RunID: l.Run.RunID, Revision: 1, Digest: p.Digest}}
	ack, _ := json.Marshal(result)
	if _, err := DecodeWorkerRunStateResult(ack, p); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(string(ack), p.Digest, strings.Repeat("b", 64), 1),
		strings.Replace(string(ack), `"exec"`, `"foreign"`, 1),
		`{"state":null,` + string(ack[1:]),
	} {
		if _, err := DecodeWorkerRunStateResult([]byte(bad), p); err == nil {
			t.Fatal("accepted invalid receipt", bad)
		}
	}
	result.Receipt.Revision++
	ack, _ = json.Marshal(result)
	if _, err := DecodeWorkerRunStateResult(ack, p); err == nil {
		t.Fatal("accepted wrong revision")
	}
}

func TestParkedGrant(t *testing.T) {
	l := promotedLeaseFixture()
	l.Run.PredecessorRunID = "source"
	l.ExecutionID = "exec"
	l.Workflow = &executor.WorkflowSpec{ProcessName: "demo", StartState: "work", ProcessYAML: `process: {name: demo, version: "1"}
initial: work
states:
 - {name: work, executor_action: work}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
`}
	l.ResumeDecisions = []executor.ResumeDecision{{ID: "decision", DecisionType: "answer", Question: "go?", Answer: "yes"}}
	p := executor.ParkedStart{SourceRunID: "source", TargetRunID: l.Run.RunID, TaskID: l.TaskID, Origin: "work", Cursor: "work", DecisionID: "decision", DecisionType: "answer", DefinitionSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(l.Workflow.ProcessYAML))), AuthorizationDigest: strings.Repeat("d", 64), Transfer: executor.ParkLegacy, Result: executor.WorkspaceResultRef{RepositoryCommonDir: t.TempDir(), Branch: "refs/heads/weft/lease/" + strings.Repeat("a", 32), HeadCommit: strings.Repeat("b", 40), BaseCommit: strings.Repeat("c", 40)}}
	lease := l.ToTaskLease()
	lease.ParkedStart = &p
	grant := WorkerLeaseResultFromTaskLease(&lease)
	params := WorkerLeaseParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}}
	CaptureWorkerLeaseSelection(&grant, 1, params.ProcessHost)
	raw, _ := json.Marshal(grant)
	decoded, err := DecodeWorkerLeaseForRequest(raw, params)
	if err != nil {
		t.Fatal(err)
	}
	got := decoded.ToTaskLease()
	if got.ParkedStart == nil || *got.ParkedStart != p || got.CapturePark || decoded.ValidateContinuation(false) == nil || decoded.ValidateContinuation(true) != nil {
		t.Fatal("lost selection or accepted unnegotiated grant")
	}
	for _, pair := range [][2]string{
		{`"source_run_id":"source"`, `"source_run_id":"other"`},
		{`"target_run_id":"run-fixture"`, `"target_run_id":"other"`},
		{`"decision_id":"decision"`, `"decision_id":"other"`},
		{`"answer":"yes"`, `"answer":null`},
		{p.DefinitionSHA256, p.AuthorizationDigest},
		{`"cursor":"work"`, `"cursor":"other"`},
		{`"transfer":"legacy"`, `"transfer":"context"`},
		{`"base_commit"`, `"unexpected"`},
		{`"version":1`, `"version":1,"version":1`},
		{`"origin":"work"`, `"origin":"work","source_revision":null`},
		{p.Result.Branch, "refs/heads/main"},
	} {
		bad := strings.Replace(string(raw), pair[0], pair[1], 1)
		if bad == string(raw) {
			t.Fatal("bad test vector", pair)
		}
		if _, err := DecodeWorkerLeaseForRecovery([]byte(bad)); err == nil {
			t.Fatal("accepted malformed recovery", pair)
		}
		if _, err := DecodeWorkerLeaseForRequest([]byte(bad), params); err == nil {
			t.Fatal("accepted malformed grant", pair)
		}
	}
}
