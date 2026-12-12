package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

func poolArtifactFixture(t *testing.T) (map[string]any, executor.ArtifactRequest) {
	t.Helper()
	run := executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool", Lease: executor.LeaseRef{Token: "token", Generation: "1"}}
	outputs := []process.OutputArtifact{{Name: "report", Path: ".weft/artifacts/report.md"}}
	hook := process.ArtifactHook{Version: 1, Handler: "opaque"}
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Hook: hook, Outputs: outputs, Binding: executor.ArtifactBinding{RunID: "run", Attempt: 1, Generation: "1", TaskRef: "task", Actor: "worker", WorkflowDigest: "digest", Stage: "compose", Visit: 1}}
	executor.SealArtifactRequest(&r)
	request, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"version": 1, "execution_id": "execution", "lease": run.Lease, "run_binding": run, "request": json.RawMessage(request)}, r
}

// TestPoolArtifactWireDecoders: both ends decode worker_artifact through closed
// decoders that refuse unknown or missing fields, foreign placements and a
// request bound to another acquisition, and accept exactly one of an
// acknowledgment or a typed refusal echoing the same acquisition.
func TestPoolArtifactWireDecoders(t *testing.T) {
	if MethodWorkerArtifact != "worker_artifact" {
		t.Fatal("worker_artifact method drifted")
	}
	base, r := poolArtifactFixture(t)
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	p, decoded, err := DecodeWorkerArtifactParams(raw)
	if err != nil || decoded.OperationKey != r.OperationKey {
		t.Fatalf("valid worker_artifact refused: %v", err)
	}
	for name, mutate := range map[string]func(map[string]any){
		"unknown key":      func(m map[string]any) { m["source_root"] = "/elsewhere" },
		"missing request":  func(m map[string]any) { delete(m, "request") },
		"version":          func(m map[string]any) { m["version"] = 2 },
		"feedback version": func(m map[string]any) { m["artifact_feedback_version"] = 3 },
		"missing lease":    func(m map[string]any) { delete(m, "lease") },
		"ad hoc placement": func(m map[string]any) {
			run := m["run_binding"].(executor.RunBinding)
			run.Placement = "adhoc"
			m["run_binding"] = run
		},
		"other run": func(m map[string]any) {
			run := m["run_binding"].(executor.RunBinding)
			run.RunID = "another-run"
			m["run_binding"] = run
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := poolArtifactFixture(t)
			mutate(m)
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := DecodeWorkerArtifactParams(raw); err == nil {
				t.Fatalf("malformed worker_artifact accepted: %s", raw)
			}
		})
	}
	ack := executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest}
	echo := p.WorkerExecutionBinding
	for name, tc := range map[string]struct {
		result WorkerArtifactResult
		ok     bool
	}{
		"ack":            {WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1, Ack: &ack}, true},
		"typed refusal":  {WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1, Refusal: "ARTIFACT_REVISION_CONFLICT"}, true},
		"untyped":        {WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1, Refusal: "nope"}, false},
		"neither":        {WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1}, false},
		"both":           {WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1, Ack: &ack, Refusal: "ARTIFACT_REVISION_CONFLICT"}, false},
		"other echo":     {WorkerArtifactResult{WorkerExecutionBinding: public.WorkerExecutionBinding{ExecutionID: "other", Run: echo.Run, Lease: echo.Lease}, Version: 1, Ack: &ack}, false},
		"foreign digest": {WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1, Ack: &executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: strings.Repeat("0", 64)}}, false},
	} {
		raw, err := json.Marshal(tc.result)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeWorkerArtifactResult(raw, p, decoded); (err == nil) != tc.ok {
			t.Errorf("%s: accepted=%v want %v (%v)", name, err == nil, tc.ok, err)
		}
	}
}

// TestPoolArtifactInspectDecoder: an inspection answers not-found, or exactly
// one recorded result that passes the direct result's checks.
func TestPoolArtifactInspectDecoder(t *testing.T) {
	if MethodWorkerArtifactInspect != "worker_artifact_inspect" {
		t.Fatal("worker_artifact_inspect method drifted")
	}
	base, _ := poolArtifactFixture(t)
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	p, r, err := DecodeWorkerArtifactParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	echo := p.WorkerExecutionBinding
	ack := executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest}
	recorded := &WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1, Ack: &ack}
	for name, tc := range map[string]struct {
		result WorkerArtifactInspectResult
		ok     bool
	}{
		"not found":       {WorkerArtifactInspectResult{WorkerExecutionBinding: echo, Version: 1}, true},
		"found":           {WorkerArtifactInspectResult{WorkerExecutionBinding: echo, Version: 1, Found: true, Result: recorded}, true},
		"found no result": {WorkerArtifactInspectResult{WorkerExecutionBinding: echo, Version: 1, Found: true}, false},
		"result unfound":  {WorkerArtifactInspectResult{WorkerExecutionBinding: echo, Version: 1, Result: recorded}, false},
		"untyped refusal": {WorkerArtifactInspectResult{WorkerExecutionBinding: echo, Version: 1, Found: true, Result: &WorkerArtifactResult{WorkerExecutionBinding: echo, Version: 1, Refusal: "nope"}}, false},
		"other echo":      {WorkerArtifactInspectResult{WorkerExecutionBinding: public.WorkerExecutionBinding{ExecutionID: "other", Run: echo.Run, Lease: echo.Lease}, Version: 1}, false},
	} {
		raw, err := json.Marshal(tc.result)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeWorkerArtifactInspectResult(raw, p, r); (err == nil) != tc.ok {
			t.Errorf("%s: accepted=%v want %v (%v)", name, err == nil, tc.ok, err)
		}
	}
}

func TestRevisionRoundsPoolFeedbackNegotiation(t *testing.T) {
	base, request := poolArtifactFixture(t)
	request.Phase = "publish"
	executor.SealArtifactRequest(&request)
	base["request"] = request
	for _, version := range []int{0, 1, public.ArtifactFeedbackIdentityVersion} {
		base["artifact_feedback_version"] = version
		raw, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		p, r, err := DecodeWorkerArtifactParams(raw)
		if err != nil || p.ArtifactFeedbackVersion != version {
			t.Fatalf("version %d lost during decode: %v", version, err)
		}
		ack := executor.ArtifactAck{
			Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey,
			InputDigest: r.InputDigest, StoredRef: "ref", Revision: "rev", Receipt: "receipt",
			LifecycleAcknowledged: true, LifecycleSatisfied: true, Review: "revision_required",
			Feedback: []string{"repair"},
		}
		result := WorkerArtifactResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Ack: &ack}
		assertFeedback := func(want bool) {
			t.Helper()
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = DecodeWorkerArtifactResult(raw, p, r); (err == nil) != want {
				t.Fatalf("version %d accepted=%t want %t: %v", version, err == nil, want, err)
			}
		}
		assertFeedback(version == 0)
		ack.Findings = []executor.ArtifactFinding{{Severity: "HIGH", Message: "repair"}}
		assertFeedback(version > 0)
		ack.Findings[0].RuleID, ack.Findings[0].TargetAnchor = "missing-proof", "AC9"
		assertFeedback(version == public.ArtifactFeedbackIdentityVersion)
	}
}
