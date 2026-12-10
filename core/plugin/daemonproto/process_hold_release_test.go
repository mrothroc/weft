package daemonproto

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

func releaseFixture(t *testing.T) WorkerReleaseHoldResult {
	t.Helper()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	snapshot := WorkerHoldReleaseSnapshot{
		CapturedAt: now, RetainedObservedAt: &now,
		ProcessDrain:     ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}},
		FreshCensusState: "unavailable", UnavailableReason: "no_authenticated_engine_host_observer",
	}
	digest, err := WorkerHoldReleaseSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return WorkerReleaseHoldResult{Audit: WorkerHoldReleaseAudit{
		AuditID: "audit", OperationID: "11111111-1111-4111-8111-111111111111",
		Provider: "provider", WorkerID: "worker", HoldID: "hold",
		ExpectedHoldRevision: 1, ResultingHoldRevision: 2, Actor: "uid:0",
		ActorSource: "local_os_project_owner", Reason: "inspected retained process evidence",
		RecordedAt: now, TaskID: "task", LeaseID: strings.Repeat("a", 64),
		Disposition: "operator_released_unproven", QueueEffect: "requeued",
		Snapshot: snapshot, SnapshotDigest: digest,
	}}
}

func releaseJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestWorkerReleaseHoldParamsStrict(t *testing.T) {
	p := WorkerReleaseHoldParams{HoldID: "hold", ExpectedHoldRevision: 1, OperationID: "11111111-1111-4111-8111-111111111111", Reason: "operator inspected"}
	good := releaseJSON(t, p)
	got, err := DecodeWorkerReleaseHoldParams(good)
	if err != nil || got != p {
		t.Fatalf("valid request: %+v/%v", got, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(good, &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields {
		t.Run("missing/"+key, func(t *testing.T) {
			m := make(map[string]json.RawMessage)
			for k, v := range fields {
				if k != key {
					m[k] = v
				}
			}
			if _, err := DecodeWorkerReleaseHoldParams(releaseJSON(t, m)); err == nil {
				t.Fatal("accepted missing required member")
			}
		})
	}
	for name, bad := range map[string]string{
		"null": "null", "empty": "{}",
		"actor":        strings.TrimSuffix(string(good), "}") + `,"actor":"uid:0"}`,
		"actor_source": strings.TrimSuffix(string(good), "}") + `,"actor_source":"local_os_project_owner"}`,
		"duplicate":    strings.TrimSuffix(string(good), "}") + `,"reason":"secret-canary"}`,
		"zero":         strings.Replace(string(good), `"expected_hold_revision":1`, `"expected_hold_revision":0`, 1),
		"fraction":     strings.Replace(string(good), `"expected_hold_revision":1`, `"expected_hold_revision":1.5`, 1),
		"negative":     strings.Replace(string(good), `"expected_hold_revision":1`, `"expected_hold_revision":-1`, 1),
		"overflow":     strings.Replace(string(good), `"expected_hold_revision":1`, `"expected_hold_revision":18446744073709551615`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeWorkerReleaseHoldParams([]byte(bad))
			if err == nil {
				t.Fatal("accepted invalid request")
			}
			if strings.Contains(err.Error(), "secret-canary") {
				t.Fatal("decoder exposed a request value")
			}
		})
	}
	for _, mutate := range []func(*WorkerReleaseHoldParams){
		func(p *WorkerReleaseHoldParams) { p.ExpectedHoldRevision = math.MaxInt64 },
		func(p *WorkerReleaseHoldParams) { p.OperationID = "not-a-uuid" },
		func(p *WorkerReleaseHoldParams) { p.Reason = "  " },
		func(p *WorkerReleaseHoldParams) { p.Reason = strings.Repeat("x", executor.FailureMessageLimit+1) },
	} {
		bad := p
		mutate(&bad)
		if _, err := DecodeWorkerReleaseHoldParams(releaseJSON(t, bad)); err == nil {
			t.Fatal("accepted invalid intent")
		}
	}
}

func TestWorkerReleaseHoldResultStrict(t *testing.T) {
	good := releaseFixture(t)
	got, err := DecodeWorkerReleaseHoldResult(releaseJSON(t, good))
	if err != nil || !reflect.DeepEqual(got, good) {
		t.Fatalf("valid receipt: %+v/%v", got, err)
	}
	for _, mutate := range []func(*WorkerReleaseHoldResult){
		func(r *WorkerReleaseHoldResult) { r.Audit.Actor = "" },
		func(r *WorkerReleaseHoldResult) { r.Audit.Actor = "uid:-1" },
		func(r *WorkerReleaseHoldResult) { r.Audit.Actor = "uid:00" },
		func(r *WorkerReleaseHoldResult) { r.Audit.ActorSource = "caller" },
		func(r *WorkerReleaseHoldResult) { r.Audit.ResultingHoldRevision = 1 },
		func(r *WorkerReleaseHoldResult) { r.Audit.LeaseID = "bearer-secret-canary" },
		func(r *WorkerReleaseHoldResult) { r.Audit.SnapshotDigest = strings.Repeat("0", 64) },
		func(r *WorkerReleaseHoldResult) { r.Audit.Snapshot.ProcessDrain.Reason = "changed" },
		func(r *WorkerReleaseHoldResult) { r.Audit.QueueEffect = "redispatched" },
		func(r *WorkerReleaseHoldResult) { r.Audit.Disposition = "proven_drained" },
		func(r *WorkerReleaseHoldResult) { r.Audit.Snapshot.FreshCensusState = "complete" },
		func(r *WorkerReleaseHoldResult) { r.Audit.Snapshot.UnavailableReason = "" },
		func(r *WorkerReleaseHoldResult) { r.Audit.RecordedAt = time.Time{} },
	} {
		bad := releaseFixture(t)
		mutate(&bad)
		_, err := DecodeWorkerReleaseHoldResult(releaseJSON(t, bad))
		if err == nil {
			t.Fatalf("accepted invalid receipt: %+v", bad)
		}
		if strings.Contains(err.Error(), "secret-canary") {
			t.Fatal("decoder exposed bearer")
		}
	}
	raw := releaseJSON(t, good)
	for name, bad := range map[string]string{
		"null":           "null",
		"missing_replay": strings.Replace(string(raw), `,"replayed":false`, "", 1),
		"null_replay":    strings.Replace(string(raw), `"replayed":false`, `"replayed":null`, 1),
		"unknown":        strings.TrimSuffix(string(raw), "}") + `,"lease_token":"secret-canary"}`,
		"null_snapshot":  strings.Replace(string(raw), string(releaseJSON(t, good.Audit.Snapshot)), "null", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeWorkerReleaseHoldResult([]byte(bad)); err == nil {
				t.Fatal("accepted invalid receipt")
			}
		})
	}
	// Correlation is optional, audit identity is not synthesized.
	good.Audit.RunID = "run"
	good.Audit.ExecutionID = "execution"
	good.Replayed = true
	if _, err := DecodeWorkerReleaseHoldResult(releaseJSON(t, good)); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerReleaseHoldNestedRequiredPresence(t *testing.T) {
	good := releaseFixture(t)
	for _, tc := range []struct {
		v      any
		decode func(json.RawMessage) error
	}{
		{good.Audit, func(raw json.RawMessage) error { _, e := DecodeWorkerHoldReleaseAudit(raw); return e }},
		{good.Audit.Snapshot, func(raw json.RawMessage) error { _, e := DecodeWorkerHoldReleaseSnapshot(raw); return e }},
	} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(releaseJSON(t, tc.v), &fields); err != nil {
			t.Fatal(err)
		}
		for key := range fields {
			if key == "retained_observed_at" {
				continue
			}
			m := make(map[string]json.RawMessage)
			for k, v := range fields {
				if k != key {
					m[k] = v
				}
			}
			if err := tc.decode(releaseJSON(t, m)); err == nil {
				t.Errorf("accepted missing %s", key)
			}
			m[key] = json.RawMessage("null")
			if err := tc.decode(releaseJSON(t, m)); err == nil {
				t.Errorf("accepted null %s", key)
			}
		}
	}
}
