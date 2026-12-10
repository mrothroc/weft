package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestSchedulerProducer_ScopedPolicyAndPreparationWire(t *testing.T) {
	source := schedulerWireAcquisition()
	key, err := SchedulerAdmissionKey(source.ProviderNamespace, source.RepoRoot, source.TaskID, "occurrence")
	if err != nil {
		t.Fatal(err)
	}
	selection := SchedulerDispatchSelection{Origin: SchedulerDispatchOrigin{ProviderNamespace: source.ProviderNamespace, RepoRoot: source.RepoRoot, WorkKey: source.TaskID, OccurrenceID: "occurrence", AdmissionKey: key}, Source: source}
	preparation := SchedulerDispatchPreparation{Version: 1, PreparationID: "preparation", ExpectedProviderNamespace: source.ProviderNamespace, Begin: DispatchSessionBegin{TaskID: source.TaskID, RepoRoot: source.RepoRoot, AgentID: "producer", ExecutionSource: "enqueue", Metadata: map[string]string{}}, Scheduler: &selection}
	transfer := SchedulerDispatchTransferParams{Version: 1, Preparation: &preparation}
	reserve := WorkSessionReserveResult{Version: 1, PreparationID: preparation.PreparationID, ProviderNamespace: source.ProviderNamespace, SessionID: "session", OwnershipToken: "token", State: "reserved"}
	reply := SchedulerDispatchTransferResult{Version: 1, Preparation: &reserve}
	raw, e := json.Marshal(transfer)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerLifecycleRequest(MethodSchedulerDispatchTransfer, raw); e != nil {
		t.Fatal(e)
	}
	body, e := json.Marshal(reply)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerLifecycleResponse(MethodSchedulerDispatchTransfer, transfer, body); e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerLifecycleResponse(MethodSchedulerDispatchReconcile, transfer, body); e == nil {
		t.Fatal("preparation response crossed method boundary")
	}
	transfer.EffectID = "mixed-final-effect"
	raw, e = json.Marshal(transfer)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerDispatchTransferParams(raw); e == nil {
		t.Fatal("mixed reservation/final-transfer request admitted")
	}
	transfer.EffectID = ""
	reserve.PreparationID = "successor"
	body, e = json.Marshal(reply)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerLifecycleResponse(MethodSchedulerDispatchTransfer, transfer, body); e == nil {
		t.Fatal("reservation reply replaced exact preparation")
	}

	parameters := json.RawMessage(`{"task_id":"task","status":"todo"}`)
	query := SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: source.ProviderNamespace, RepoRoot: source.RepoRoot, Limit: 1, Policy: &SchedulerDispatchPolicyRequest{Selection: selection, Kind: MethodWorkflowStartState, Parameters: parameters}}
	raw, e = json.Marshal(query)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerLifecycleRequest(MethodSchedulerDispatchReconcile, raw); e != nil {
		t.Fatal(e)
	}
	digest, e := DispatchRequestDigest(parameters)
	if e != nil {
		t.Fatal(e)
	}
	result := SchedulerDispatchReconcileResult{Version: 1, ProviderNamespace: source.ProviderNamespace, RepoRoot: source.RepoRoot, Observations: []SchedulerDispatchObservation{}, Complete: true, Policy: &SchedulerDispatchPolicyResult{Selection: selection, Kind: MethodWorkflowStartState, InputDigest: digest, Result: json.RawMessage(`{"start_state":"todo","source":"status_match"}`)}}
	body, e = json.Marshal(result)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerLifecycleResponse(MethodSchedulerDispatchReconcile, query, body); e != nil {
		t.Fatal(e)
	}
	discovery := query
	discovery.Policy = nil
	if _, e = DecodeSchedulerLifecycleResponse(MethodSchedulerDispatchReconcile, discovery, body); e == nil {
		t.Fatal("policy response accepted as empty discovery")
	}
	query.RunID = "mixed-discovery"
	raw, e = json.Marshal(query)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DecodeSchedulerDispatchReconcileParams(raw); e == nil {
		t.Fatal("policy read mixed with exact-run discovery")
	}
	query.RunID = ""
	for _, change := range []string{"selection", "kind", "digest"} {
		t.Run(change, func(t *testing.T) {
			changed := *result.Policy
			switch change {
			case "selection":
				changed.Selection.Source.AcquisitionID = "successor"
			case "kind":
				changed.Kind = "prerequisite_check"
			case "digest":
				changed.InputDigest = digest[:63] + "0"
				if changed.InputDigest == digest {
					changed.InputDigest = digest[:63] + "1"
				}
			}
			reply := result
			reply.Policy = &changed
			body, e := json.Marshal(reply)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = DecodeSchedulerLifecycleResponse(MethodSchedulerDispatchReconcile, query, body); e == nil {
				t.Fatal("uncorrelated policy result accepted")
			}
		})
	}
}
