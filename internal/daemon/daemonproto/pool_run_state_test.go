package daemonproto

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func poolStateParams(t *testing.T) (public.WorkerRunStateParams, map[string]any) {
	t.Helper()
	l := contractLease()
	p := public.WorkerRunStateParams{WorkerExecutionBinding: public.WorkerExecutionBinding{ExecutionID: "execution", Lease: &l.Run.Lease, Run: &l.Run}, Version: 1, Operation: "context"}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err = json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	if _, err = public.DecodeWorkerRunStateParams(raw); err != nil {
		t.Fatalf("positive context rejected: %v", err)
	}
	return p, object
}

func TestPoolRunStateOperationRejectsPresentForeignFields(t *testing.T) {
	for _, field := range []string{"run_id", "scope", "expected_revision", "mutation", "digest"} {
		t.Run(field, func(t *testing.T) {
			_, object := poolStateParams(t)
			object[field] = nil
			raw, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = public.DecodeWorkerRunStateParams(raw); err == nil {
				t.Fatalf("context accepted present %s=null from another operation", field)
			}
		})
	}
}

func TestPoolRunStateReceiptRequiresExactMutation(t *testing.T) {
	p, _ := poolStateParams(t)
	p.Operation = "apply"
	rev := uint64(2)
	p.ExpectedRevision = &rev
	p.Mutation = &executor.RunStateMutation{Kind: "begin_visit", Stage: "draft"}
	p.Digest = executor.RunStateMutationDigest(rev, *p.Mutation)
	r := public.WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Operation: "apply", Receipt: &executor.RunStateReceipt{RunID: p.Run.RunID, Revision: 3, Digest: p.Digest}}
	for _, field := range []string{"valid", "digest", "revision", "binding", "shape"} {
		t.Run(field, func(t *testing.T) {
			copy := r
			receipt := *r.Receipt
			copy.Receipt = &receipt
			switch field {
			case "digest":
				receipt.Digest = "wrong"
			case "revision":
				receipt.Revision++
			case "binding":
				copy.ExecutionID = "wrong"
			case "shape":
				copy.State = &executor.RunState{}
			}
			raw, err := json.Marshal(copy)
			if err != nil {
				t.Fatal(err)
			}
			_, err = public.DecodeWorkerRunStateResult(raw, p)
			if (err == nil) != (field == "valid") {
				t.Fatalf("receipt validation %s: %v", field, err)
			}
		})
	}
}

func TestPoolRunStateContextLocatorBinding(t *testing.T) {
	p, _ := poolStateParams(t)
	source := t.TempDir()
	directory, err := executor.RetainedSessionDirectory(source, p.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	c := public.WorkerRunStateContext{ScopeID: source, Subject: executor.RunStateSubject{Owner: "provider", Store: "store", TaskRef: "task"}, AuthorRef: "worker", Workflow: executor.RunStateWorkflow{Name: "workflow", SHA256: "digest"}, ExecutionID: p.ExecutionID, Run: *p.Run, SessionDirectory: directory}
	r := public.WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Operation: "context", Context: &c}
	for _, invalid := range []bool{false, true} {
		copy := r
		context := c
		copy.Context = &context
		if invalid {
			context.SessionDirectory = t.TempDir()
		}
		raw, err := json.Marshal(copy)
		if err != nil {
			t.Fatal(err)
		}
		_, err = public.DecodeWorkerRunStateResult(raw, p)
		if (err != nil) != invalid {
			t.Fatalf("context accepted unrelated session locator: invalid=%t err=%v", invalid, err)
		}
	}
}

func TestPoolRunStateOpaqueContextLocatorBinding(t *testing.T) {
	p, _ := poolStateParams(t)
	p.Run.RunID = "../../../outside-source"
	source := t.TempDir()
	for _, valid := range []bool{false, true} {
		directory := filepath.Join(source, ".weft", "run-sessions", p.Run.RunID)
		if valid {
			directory = filepath.Join(source, ".weft", "run-sessions", "r-5ab50b454bc987731ba8f35f9e9b75655e618489a5331f6112dea79cd4df327e")
		}
		c := public.WorkerRunStateContext{ScopeID: source, Subject: executor.RunStateSubject{Owner: "provider", Store: "store"}, AuthorRef: "worker", Workflow: executor.RunStateWorkflow{Name: "workflow", SHA256: "digest"}, ExecutionID: p.ExecutionID, Run: *p.Run, SessionDirectory: directory}
		raw, err := json.Marshal(public.WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Operation: "context", Context: &c})
		if err != nil {
			t.Fatal(err)
		}
		_, err = public.DecodeWorkerRunStateResult(raw, p)
		if (err == nil) != valid {
			t.Errorf("opaque locator valid=%t: err=%v", valid, err)
		}
	}
}

func TestPoolRunContractExecutionVersions(t *testing.T) {
	for _, version := range []string{"1", "0", "2", "null", "true"} {
		for _, field := range []string{"execution_settings_version", "run_state_version", "pool_artifact_hooks_version"} {
			raw := json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"` + field + `":` + version + `}`)
			_, err := DecodeRunContractResult(raw)
			if (err == nil) != (version == "1") {
				t.Fatalf("execution negotiation %s=%s: %v", field, version, err)
			}
		}
	}
}
