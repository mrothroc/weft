package poolstore

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/fleetssh"
)

func liveBinding(s *Store, reg Registration) fleetssh.SessionBinding {
	return fleetssh.SessionBinding{
		EnrollmentID: reg.Fleet.EnrollmentID, Project: s.root, Instance: reg.SessionInstance,
		Revision: reg.Fleet.Revision, AuthorityEpoch: reg.Fleet.AuthorityEpoch,
	}
}

func committedByInstance(t *testing.T, s *Store, live ...fleetssh.SessionBinding) map[string]fleetssh.CommittedSession {
	t.Helper()
	got, err := s.CommittedSessions(t.Context(), live)
	if err != nil {
		t.Fatalf("committed sessions: %v", err)
	}
	if len(got) != len(live) {
		t.Fatalf("committed sessions returned %d rows for %d live bindings", len(got), len(live))
	}
	out := map[string]fleetssh.CommittedSession{}
	for i, c := range got {
		if c.Binding != live[i] {
			t.Fatalf("row %d answers %+v, want the live binding %+v in order", i, c.Binding, live[i])
		}
		out[c.Binding.Instance] = c
	}
	return out
}

// TestFleetCommittedSessionsFollowsEachMutation reads the committed admission
// of real sessions after a rotation promotion and a revocation. Rotation keeps
// the session with a live grant draining (its channel must survive) and fences
// the idle one; revocation marks every session of the enrollment revoked.
func TestFleetCommittedSessionsFollowsEachMutation(t *testing.T) {
	s, e, live := fleetEnrollmentFixture(t)
	idle := live
	idle.SessionInstance = "idle-instance"
	seedFleetWorker(t, s, live, "open")
	seedFleetWorker(t, s, idle, "open")
	enqueueFleetTestRun(t, s, "running", live.Engines[0])
	mustOffer(t, s, live, "live-poll")
	other, _ := otherFleetWorker(t, s, e, live)
	stranger := liveBinding(s, live)
	stranger.Instance = "never-registered"
	foreign := liveBinding(s, live)
	foreign.EnrollmentID = other.Fleet.EnrollmentID

	before := committedByInstance(t, s, liveBinding(s, live), liveBinding(s, idle), stranger)
	for _, instance := range []string{live.SessionInstance, idle.SessionInstance} {
		if c := before[instance]; !c.Known || c.EnrollmentRevoked || c.Admission != fleetssh.AdmissionOpen {
			t.Errorf("before rotation %s = %+v, want known open", instance, c)
		}
	}
	if c := before[stranger.Instance]; c.Known {
		t.Errorf("unregistered instance reported known: %+v", c)
	}

	next := successorEnrollment(e, e.NativeScopeID)
	pending := mustStageEnrollment(t, s, e, next)
	if _, err := s.CompleteEnrollmentProof(t.Context(), pending, fleetssh.ReadinessResult{ScopeID: next.NativeScopeID, Build: next.ExpectedBuild}, nil); err != nil {
		t.Fatalf("promote rotation: %v", err)
	}
	rotated := committedByInstance(t, s, liveBinding(s, live), liveBinding(s, idle))
	if c := rotated[live.SessionInstance]; !c.Known || c.Admission != fleetssh.AdmissionDraining {
		t.Errorf("rotated session with a live grant = %+v, want draining", c)
	}
	if c := rotated[idle.SessionInstance]; !c.Known || c.Admission != fleetssh.AdmissionFenced {
		t.Errorf("rotated idle session = %+v, want fenced", c)
	}
	if c := committedByInstance(t, s, foreign)[foreign.Instance]; c.Known {
		t.Errorf("a binding naming another enrollment matched this session: %+v", c)
	}

	promoted := enrollmentFromStore(t, s, e.WorkerID)
	if _, err := s.Revoke(t.Context(), revokeRequest(promoted)); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	otherBinding := liveBinding(s, other)
	revoked := committedByInstance(t, s, liveBinding(s, live), liveBinding(s, idle), otherBinding)
	for _, instance := range []string{live.SessionInstance, idle.SessionInstance} {
		if c := revoked[instance]; !c.Known || !c.EnrollmentRevoked || c.Admission != fleetssh.AdmissionFenced {
			t.Errorf("after revoke %s = %+v, want known, revoked and fenced", instance, c)
		}
	}
	if c := revoked[other.SessionInstance]; !c.Known || c.EnrollmentRevoked || c.Admission != fleetssh.AdmissionOpen {
		t.Errorf("revocation reached another enrollment's session: %+v", c)
	}
}

func TestFleetCommittedSessionsScopesToTheStoreProject(t *testing.T) {
	s, _, live := fleetEnrollmentFixture(t)
	seedFleetWorker(t, s, live, "open")
	elsewhere := liveBinding(s, live)
	elsewhere.Project = "/another/project"
	if c := committedByInstance(t, s, elsewhere)[live.SessionInstance]; c.Known {
		t.Errorf("a binding for another project matched this store's session: %+v", c)
	}
}

// The admission spellings are mirrored in fleetssh. Pin them to the schema's
// CHECK so neither side can drift alone.
func TestFleetSessionAdmissionMatchesSchema(t *testing.T) {
	match := regexp.MustCompile(`admission TEXT CHECK\(admission IN \(([^)]*)\)\)`).FindStringSubmatch(poolWorkersDDL)
	if match == nil {
		t.Fatal("pool_workers admission CHECK not found")
	}
	var schema []string
	for _, quoted := range strings.Split(match[1], ",") {
		schema = append(schema, strings.Trim(strings.TrimSpace(quoted), "'"))
	}
	mirrored := []string{string(fleetssh.AdmissionOpen), string(fleetssh.AdmissionDraining), string(fleetssh.AdmissionFenced)}
	slices.Sort(schema)
	slices.Sort(mirrored)
	if !slices.Equal(schema, mirrored) {
		t.Fatalf("schema admission values %v, fleetssh mirror %v", schema, mirrored)
	}
	for _, value := range schema {
		if got, err := sessionAdmission(value); err != nil || string(got) != value {
			t.Errorf("convert %q = %q, %v", value, got, err)
		}
	}
	if _, err := sessionAdmission("draning"); err == nil {
		t.Error("conversion accepted an unknown admission spelling")
	}
}

func TestFleetCommittedSessionsWithNoBindings(t *testing.T) {
	s, _, _ := fleetEnrollmentFixture(t)
	for _, live := range [][]fleetssh.SessionBinding{nil, {}} {
		if got, err := s.CommittedSessions(t.Context(), live); err != nil || len(got) != 0 {
			t.Fatalf("empty read = %v, %v", got, err)
		}
		if got, err := s.committedSessionBatch(t.Context(), live); err != nil || len(got) != 0 {
			t.Fatalf("empty batch = %v, %v: a batch with no bindings must not build an empty VALUES list", got, err)
		}
	}
}
