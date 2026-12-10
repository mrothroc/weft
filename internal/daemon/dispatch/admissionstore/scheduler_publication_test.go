package admissionstore

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestSchedulerProducer_CapacityPublication(t *testing.T) {
	root := t.TempDir()
	s := New(filepath.Join(root, "daemon.db"))
	request := capacityRequest(t, root, "publication-r")
	r, _, err := s.ReserveSchedulerCapacity(t.Context(), request, 1)
	if err != nil {
		t.Fatal(err)
	}
	grant := capacityGrant(t, request, "occurrence-a", "source-a")
	r, err = s.AttachSchedulerOccurrence(t.Context(), r, "scheduler-queue", grant)
	if err != nil {
		t.Fatal(err)
	}
	origin := daemonproto.SchedulerDispatchOrigin{ProviderNamespace: request.ProviderNamespace, RepoRoot: root, WorkKey: grant.Grant.Item.Key, OccurrenceID: grant.OccurrenceID, AdmissionKey: grant.AdmissionKey}
	reserve := daemonproto.SchedulerDispatchPreparation{Version: 1, PreparationID: "scheduler-preparation", ExpectedProviderNamespace: request.ProviderNamespace, Begin: daemonproto.DispatchSessionBegin{TaskID: grant.Grant.Item.Key, RepoRoot: root, AgentID: "producer", ExecutionSource: "enqueue", Metadata: map[string]string{}}, Scheduler: &daemonproto.SchedulerDispatchSelection{Origin: origin, Source: grant.Grant.Acquisition}}
	raw, err := json.Marshal(reserve)
	if err != nil {
		t.Fatal(err)
	}
	input := digest([]byte("frozen scheduler input"))
	if err = s.PrepareSession(t.Context(), "scheduler-queue", "scheduler", grant.AdmissionKey, input, raw, time.Now()); err != nil {
		t.Fatalf("scheduler intent: %v", err)
	}
	pending, err := New(s.path).UnfinishedPreparations(t.Context(), "scheduler-queue", "scheduler", grant.AdmissionKey, grant.Grant.Item.Key, root)
	if err != nil || len(pending) != 1 || !reflect.DeepEqual(pending[0], reserve) {
		t.Fatalf("restart lost exact selection: %+v %v", pending, err)
	}
	held := daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: reserve.PreparationID, ProviderNamespace: request.ProviderNamespace, SessionID: "session-a", OwnershipToken: "token-a", State: "reserved"}
	body, err := json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordReservation(t.Context(), reserve.PreparationID, body, time.Now()); err != nil {
		t.Fatal(err)
	}
	c := Candidate{Scope: "scheduler-queue", Kind: "scheduler", Key: grant.AdmissionKey, Digest: input, SessionRef: held.SessionID, FrozenRequest: []byte(`{"workflow":"frozen"}`)}
	if _, _, err = s.Resolve(t.Context(), c, func() string { return "unguarded-run" }); err == nil {
		t.Fatal("scheduler bypassed guarded publication and quota binding through Resolve")
	}
	// A failed publication must roll back both run entropy and capacity attachment.
	if _, _, err = s.PublishPreparation(t.Context(), c, reserve.PreparationID, "", func() string { return "" }); err == nil {
		t.Fatal("invalid run published")
	}
	unchanged, err := New(s.path).ReadSchedulerCapacity(t.Context(), request.ReservationID)
	if err != nil || !reflect.DeepEqual(r, unchanged) {
		t.Fatalf("failed publication changed R: %+v %v", unchanged, err)
	}
	record, created, err := s.PublishPreparation(t.Context(), c, reserve.PreparationID, "", func() string { return "run-a" })
	if err != nil || !created {
		t.Fatalf("publication: %+v %v %v", record, created, err)
	}
	bound, err := New(s.path).ReadSchedulerCapacity(t.Context(), request.ReservationID)
	if err != nil || bound.RunID != record.Run.RunID || bound.ProviderAdmissionKey != record.ProviderAdmissionKey || bound.State != "candidate" || bound.Revision != r.Revision+1 {
		t.Fatalf("candidate and quota not atomically bound: %+v %v", bound, err)
	}
	// Quota is not retired by pre-transfer publication or a process restart.
	if _, _, err = s.ReserveSchedulerCapacity(t.Context(), capacityRequest(t, root, "r2"), 1); !errors.Is(err, ErrSchedulerCapacity) {
		t.Fatalf("published run stopped counting: %v", err)
	}
	replay, created, err := New(s.path).PublishPreparation(t.Context(), c, reserve.PreparationID, "", func() string { t.Fatal("replay minted run"); return "" })
	if err != nil || created || replay.Run.RunID != record.Run.RunID {
		t.Fatalf("publication replay changed run: %+v %v %v", replay, created, err)
	}
}
