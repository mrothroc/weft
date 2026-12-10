//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_RepeatedPassDedup(t *testing.T) {
	lost := false
	f, deps, selected := schedulerServiceFixture(t, func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		result, err := next(ctx, method, raw)
		if method == hostproto.MethodEnqueue && err == nil && !lost {
			lost = true
			return nil, context.DeadlineExceeded
		}
		return result, err
	})
	input := dispatch.EnqueueInput{Executor: "engine"}
	first, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), input, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := first.Submit(t.Context())
	first.FinalizeSession(t.Context())
	if err == nil || !lost || accepted.RunID == "" || accepted.SubmissionOutcome != dispatch.SubmissionUnknown {
		t.Fatalf("native accepted-reply-loss fixture: %+v %v", accepted, err)
	}
	original, err := deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), selected.ReservationID)
	if err != nil || original.RunID != accepted.RunID || original.Key != selected.AdmissionKey || original.ProviderAdmissionKey == "" {
		t.Fatalf("original durable key/run missing: %+v %v", original, err)
	}
	publications := 0
	for i := 0; i < 6; i++ {
		cold := deps
		cold.AdmissionJournal = admissionstore.New(filepath.Join(deps.ProjectRoot, "daemon.db"))
		replay, e := dispatch.NewService(cold).PrepareSchedulerDispatch(t.Context(), input, selected, dispatch.ConfigSnapshot{})
		if e != nil {
			t.Errorf("same-key replay %d cannot recover original journal key=%s provider_key=%s run=%s: %v", i, original.Key, original.ProviderAdmissionKey, original.RunID, e)
			continue
		}
		out, e := replay.Submit(t.Context())
		replay.FinalizeSession(t.Context())
		if e != nil || out.SubmissionOutcome != dispatch.SubmissionAccepted || out.AdmissionKey != selected.AdmissionKey || out.RunID != original.RunID {
			t.Errorf("same-key replay %d changed original acceptance: got=%+v err=%v original=%+v", i, out, e, original)
		}
		if e == nil && out.SubmissionOutcome == dispatch.SubmissionAccepted && out.RunID == original.RunID && out.AdmissionKey == original.Key {
			publications++
		}
		current, e := cold.AdmissionJournal.ReadSchedulerCapacity(t.Context(), selected.ReservationID)
		if e != nil || current.RunID != original.RunID || current.ProviderAdmissionKey != original.ProviderAdmissionKey || current.Key != original.Key {
			t.Fatalf("replay rotated durable identity: %+v %v", current, e)
		}
	}
	if publications != 6 {
		t.Errorf("same-key acceptance replay count=%d want6 for original run=%s key=%s", publications, original.RunID, original.Key)
	}
	var count int
	if e := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=?", selected.Grant.Item.Key, original.RunID, original.ProviderAdmissionKey).Scan(&count); e != nil || count != 1 {
		t.Fatalf("same-key native admission count=%d %v", count, e)
	}
	backend, lease := schedulerHostWorker(t, f)
	bridge := &schedulerExecutionBridge{b: backend}
	engine, record := schedulerCLIEngine(t, bridge, "#!/bin/sh\ncat >/dev/null\nprintf 'one deduplicated execution'\n")
	_, e := schedulerRunLease(t.Context(), schedulerExecutionRunner(t, bridge, engine, nil, deps.ProjectRoot), bridge, lease)
	if e != nil {
		t.Fatal(e)
	}
	if len(record.quests) != 1 {
		t.Fatalf("replay executed %d times", len(record.quests))
	}
	if e := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND status='completed' AND run_attempt=1", selected.Grant.Item.Key).Scan(&count); e != nil || count != 1 {
		t.Fatalf("replayed worker execution count=%d %v", count, e)
	}
	t.Logf("DEDUP_PIN scheduler_key=%s provider_key=%s run=%s replay_publications=%d executions=1", original.Key, original.ProviderAdmissionKey, original.RunID, publications)
}
