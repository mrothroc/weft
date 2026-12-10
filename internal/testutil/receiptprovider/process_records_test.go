package receiptprovider

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestRuntimeSelectedLeaseRecordsSurviveReopen(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	p.path = filepath.Join(t.TempDir(), "records.json")
	if err := p.EnableRuntime(request.LifecycleBinding.RepoRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitGuarded(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	invoke := func(method string, v any) (json.RawMessage, error) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if method == public.MethodWorkerProcessRecord {
			if _, err := public.DecodeWorkerProcessRecordParams(raw); err != nil {
				t.Fatalf("invalid refusal-test input: %v", err)
			}
		}
		return p.InvokeRuntime(t.Context(), "peer", method, raw)
	}
	if _, err := invoke(host.MethodWorkerRegister, host.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "worker", MaxParallel: 1, Engines: []string{"fixture"}}}); err != nil {
		t.Fatal(err)
	}
	if err := p.RuntimeControl(true, ""); err != nil {
		t.Fatal(err)
	}
	origin := public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	if _, err := invoke(public.MethodWorkerLease, json.RawMessage(`{"run_contract_version":1}`)); err == nil {
		t.Fatal("old peer was granted or treated as no work")
	} else {
		var kind interface{ ErrorKind() string }
		if !errors.As(err, &kind) || kind.ErrorKind() != public.ErrorKindProcessDrainRequired {
			t.Fatal("lost strict selection refusal", err)
		}
	}
	raw, err := invoke(public.MethodWorkerLease, public.WorkerLeaseParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: origin})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := public.DecodeWorkerLeaseForRecovery(raw)
	if err != nil || lease.ProcessHost != origin {
		t.Fatal("selected grant lost captured origin", err)
	}
	binding := executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Run: lease.Run, Lease: lease.Run.Lease}
	resolvedRaw, err := invoke(host.MethodWorkerResolveRunBinding, host.WorkerResolveRunBindingParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: origin, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := host.DecodeWorkerResolveRunBindingResultForRecovery(resolvedRaw, lease.Run.Lease)
	if err != nil || resolved.ProcessHost != origin || !resolved.Run.Equal(lease.Run) {
		t.Fatal("saved grant lost selection", err)
	}
	record := public.WorkerProcessRecordParams{Version: 1, Binding: binding, Host: origin, Record: public.ProcessLaunchRecord{Nonce: "launch", Phase: "launch_pending"}}
	raw, err = invoke(public.MethodWorkerProcessRecord, record)
	if err != nil {
		t.Fatal("record was not persisted", err)
	}
	ack, err := public.DecodeWorkerProcessRecordResult(raw)
	if err != nil || ack.Replayed {
		t.Fatal("invalid record receipt", err)
	}
	encoded, _ := json.Marshal(record)
	digest, _ := public.DispatchRequestDigest(encoded)
	if ack.PayloadDigest != digest {
		t.Fatal("record receipt did not bind exact payload")
	}
	snapshot, err := p.RuntimeSnapshot()
	if err != nil || len(snapshot.Queue[0].ProcessRecords) != 1 || snapshot.Queue[0].ProcessRecords[0].Params.Binding.Lease.Token != "" || snapshot.Queue[0].ProcessRecords[0].Params.Binding.Run.Lease.Token != "" {
		t.Fatal("record inspection leaked bearer data", err)
	}
	p, err = OpenSettlement(p.path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = invoke(public.MethodWorkerProcessRecord, record)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := public.DecodeWorkerProcessRecordResult(raw)
	if err != nil || !replay.Replayed || replay.PayloadDigest != ack.PayloadDigest {
		t.Fatal("record lost on reopen", err)
	}
	count := uint64(0)
	record.Record = public.ProcessLaunchRecord{Nonce: "launch", Phase: "finished", Evidence: &execproc.ProcessEvidence{Nonce: "launch", NotStarted: true, DrainKnown: true}, Uncertainty: "none", OutageCount: &count}
	if _, err = invoke(public.MethodWorkerProcessRecord, record); err != nil {
		t.Fatal(err)
	}
	observed := public.WorkerProcessRecordParams{Version: 1, Binding: binding, Host: origin, Record: public.ProcessLaunchRecord{Nonce: "observed", Phase: "launch_pending"}}
	if _, err = invoke(public.MethodWorkerProcessRecord, observed); err != nil {
		t.Fatal(err)
	}
	id := execproc.ProcessIdentity{PID: 123, ParentPID: 1, Group: 123, Birth: "birth", Nonce: "observed"}
	observed.Record = public.ProcessLaunchRecord{Nonce: "observed", Phase: "running", Evidence: &execproc.ProcessEvidence{Nonce: "observed", Leader: id, Owned: []execproc.ProcessIdentity{id}}}
	if _, err = invoke(public.MethodWorkerProcessRecord, observed); err != nil {
		t.Fatal(err)
	}
	observed.Record.Phase = "finished"
	observed.Record.Uncertainty = "none"
	observed.Record.OutageCount = &count
	observed.Record.Evidence.Joined = true
	observed.Record.Evidence.DrainKnown = true
	if _, err = invoke(public.MethodWorkerProcessRecord, observed); err != nil {
		t.Fatal(err)
	}
	record.Record.Uncertainty = "sticky"
	if _, err = invoke(public.MethodWorkerProcessRecord, record); err == nil {
		t.Fatal("changed record replay accepted")
	}
	record.Record = public.ProcessLaunchRecord{Nonce: "orphan", Phase: "finished", Evidence: &execproc.ProcessEvidence{Nonce: "orphan", NotStarted: true, DrainKnown: true}, Uncertainty: "none", OutageCount: &count}
	if _, err = invoke(public.MethodWorkerProcessRecord, record); err == nil {
		t.Fatal("unannounced finish accepted")
	}
	record.Record = public.ProcessLaunchRecord{Nonce: "foreign", Phase: "launch_pending"}
	record.Host.BootID = origin.ScopeID
	if _, err = invoke(public.MethodWorkerProcessRecord, record); err == nil {
		t.Fatal("foreign origin accepted")
	}
	record.Host = origin
	record.Binding.Lease.Generation = "foreign"
	record.Binding.Run.Lease.Generation = "foreign"
	if _, err = invoke(public.MethodWorkerProcessRecord, record); err == nil {
		t.Fatal("foreign acquisition accepted")
	}
}
