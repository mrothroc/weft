package poolstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

func processFixture(t *testing.T) (*Store, Registration, ExecutionRef, *time.Time) {
	t.Helper()
	root := projectRoot(t)
	now := testTime
	s := openPool(t, root, func() time.Time { return now })
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, s, reg)
	enqueueRouted(t, s, "first", "local", "engine", 1)
	ref := mustOffer(t, s, reg, "first").ExecutionRef(root)
	if err := s.AckExecution(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	return s, reg, ref, &now
}

func unknownTerminal(ref ExecutionRef) TerminalRequest {
	return TerminalRequest{ExecutionRef: ref, Kind: TerminalFail, OperationKey: "failed",
		Drain: &executor.DrainEvidence{State: "unknown"}}
}

func settleUnknown(t *testing.T, s *Store, ref ExecutionRef) {
	t.Helper()
	if receipt, err := s.SettleTerminal(t.Context(), unknownTerminal(ref)); err != nil || !receipt.CapacityHeld {
		t.Fatalf("terminal receipt = %+v, %v", receipt, err)
	}
}

func onlyProcessHold(t *testing.T, s *Store) ProcessHold {
	t.Helper()
	holds, err := s.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatalf("holds = %+v, %v", holds, err)
	}
	return holds[0]
}

func TestUnprovenTerminalHoldIsListedAndBlocksAdmission(t *testing.T) {
	s, reg, ref, now := processFixture(t)
	ctx := t.Context()
	settleUnknown(t, s, ref)
	hold := onlyProcessHold(t, s)
	if hold.HoldID == "" || hold.Revision != 1 || hold.CapacityState != "held" || hold.MaterialState != "held" ||
		hold.WorkerID != reg.WorkerID || hold.Generation != 1 || hold.RunID != ref.Binding.Run.RunID ||
		hold.TaskRef != ref.Binding.TaskID || hold.RowKey != ref.Binding.Lease.Token ||
		hold.MaterialRoot != reg.ProjectRoot || !hold.HeldAt.Equal(*now) || hold.Drain.State != "unknown" {
		t.Fatalf("unexpected hold: %+v", hold)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM pool_operations WHERE run_row=? AND kind='terminal-hold'", hold.RowKey).Scan(&count); err != nil || count != 1 {
		t.Fatalf("terminal-hold operations = %d, %v", count, err)
	}
	enqueueRouted(t, s, "next", "local", "engine", 1)
	blocked := func(s *Store) {
		t.Helper()
		if _, err := s.AcquireNext(ctx, offerRequest(reg, "blocked")); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("held worker admission = %v", err)
		}
	}
	blocked(s)
	*now = now.Add(30 * 24 * time.Hour)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPool(t, reg.ProjectRoot, func() time.Time { return *now })
	blocked(s)
	settleUnknown(t, s, ref)
	if after := onlyProcessHold(t, s); after.HoldID != hold.HoldID || after.Revision != hold.Revision {
		t.Fatalf("hold changed after reopen and replay: %+v", after)
	}
}

func auditedRelease(h ProcessHold) bool {
	return h.CapacityState == "operator_released_unproven" && h.Release != nil &&
		h.Release.Audit.HoldID == h.HoldID && h.Release.Audit.ResultingHoldRevision == h.Revision
}

func TestReleaseHoldIsTheOnlyAuditedRelease(t *testing.T) {
	s, reg, ref, now := processFixture(t)
	ctx := t.Context()
	settleUnknown(t, s, ref)
	hold := onlyProcessHold(t, s)
	p := daemonproto.WorkerReleaseHoldParams{HoldID: hold.HoldID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), Reason: "accept retained material"}
	const actor, source = "uid:501", "local_os_project_owner"
	for _, tc := range []struct {
		name          string
		rev           uint64
		reason, actor string
		want          error
	}{
		{"stale", 2, p.Reason, actor, ErrConflict},
		{"empty reason", 1, "", actor, ErrInvalid},
		{"empty actor", 1, p.Reason, "", ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := p
			bad.ExpectedHoldRevision, bad.Reason = tc.rev, tc.reason
			if _, err := s.ReleaseProcessHold(ctx, bad, tc.actor, source); !errors.Is(err, tc.want) {
				t.Fatalf("release = %v, want %v", err, tc.want)
			}
		})
	}
	// Challenge the assertion independently of release by forging only capacity.
	if _, err := s.db.ExecContext(ctx, "UPDATE pool_process_holds SET capacity_state='operator_released_unproven',hold_revision=2 WHERE hold_id=?", p.HoldID); err != nil {
		t.Fatal(err)
	}
	forged := onlyProcessHold(t, s)
	if auditedRelease(forged) || forged.Release != nil {
		t.Fatalf("state without a receipt passed audit integrity: %+v", forged)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE pool_process_holds SET capacity_state='held',hold_revision=1 WHERE hold_id=?", p.HoldID); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Second)
	released, err := s.ReleaseProcessHold(ctx, p, actor, source)
	if err != nil {
		t.Fatal(err)
	}
	a := released.Audit
	digest, err := daemonproto.WorkerHoldReleaseSnapshotDigest(a.Snapshot)
	if err != nil || digest != a.SnapshotDigest || a.OperationID != p.OperationID || a.Actor != actor ||
		a.ActorSource != source || a.ExpectedHoldRevision != 1 || a.ResultingHoldRevision != 2 ||
		a.Disposition != "operator_released_unproven" || a.QueueEffect != "not_runnable" ||
		a.Snapshot.ProcessDrain.State != "unknown" || !a.Snapshot.CapturedAt.Equal(*now) ||
		a.Snapshot.RetainedObservedAt == nil || !a.Snapshot.RetainedObservedAt.Equal(testTime) ||
		a.Snapshot.FreshCensusState != "unavailable" || a.Snapshot.UnavailableReason != "no_authenticated_engine_host_observer" {
		t.Fatalf("unexpected audit: %+v, %v", a, err)
	}
	next := enqueueRouted(t, s, "next", "local", "engine", 1)
	if offer := mustOffer(t, s, reg, "after-release"); offer.Run.RunID != next.RunID {
		t.Fatal("released worker did not offer the next run")
	}
	if after := onlyProcessHold(t, s); !auditedRelease(after) || after.MaterialState != "held" || after.Release.Audit.AuditID != a.AuditID {
		t.Fatalf("released hold lost its material debt or audit: %+v", after)
	}
	replay, err := s.ReleaseProcessHold(ctx, p, actor, source)
	if err != nil || !replay.Replayed || replay.Audit.AuditID != a.AuditID {
		t.Fatalf("release replay = %+v, %v", replay, err)
	}
	bad := p
	bad.Reason += " changed"
	if _, err := s.ReleaseProcessHold(ctx, bad, actor, source); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed intent = %v", err)
	}
	bad.OperationID, bad.ExpectedHoldRevision = uuid.NewString(), 2
	if _, err := s.ReleaseProcessHold(ctx, bad, actor, source); !errors.Is(err, ErrConflict) {
		t.Fatalf("second release = %v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM pool_process_recovery_operations WHERE hold_id=? AND action='release_hold' AND operation_id=?", p.HoldID, p.OperationID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("release audit rows = %d, %v", count, err)
	}
}

func processLaunches(ref ExecutionRef) (pending, running, finished daemonproto.WorkerProcessRecordParams) {
	const nonce = "launch"
	id := execproc.ProcessIdentity{PID: 123, Group: 123, Birth: "birth", Nonce: nonce}
	pending = daemonproto.WorkerProcessRecordParams{
		Version: 1, Binding: ref.Binding,
		Host:   daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)},
		Record: daemonproto.ProcessLaunchRecord{Nonce: nonce, Phase: "launch_pending"},
	}
	running = pending
	running.Record = daemonproto.ProcessLaunchRecord{Nonce: nonce, Phase: "running",
		Evidence: &execproc.ProcessEvidence{Nonce: nonce, Leader: id, Owned: []execproc.ProcessIdentity{id}}}
	finished = pending
	finished.Record = daemonproto.ProcessLaunchRecord{Nonce: nonce, Phase: "finished", Uncertainty: "none",
		OutageCount: new(uint64), Evidence: &execproc.ProcessEvidence{Nonce: nonce, Leader: id, Owned: []execproc.ProcessIdentity{id}, Joined: true}}
	return
}

func recordLaunch(t *testing.T, s *Store, ref ExecutionRef, p daemonproto.WorkerProcessRecordParams, want error, replay bool) {
	t.Helper()
	got, err := s.RecordProcessLaunch(t.Context(), ref, p)
	if !errors.Is(err, want) {
		t.Fatalf("record %s = %v, want %v", p.Record.Phase, err, want)
	}
	if want == nil {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := daemonproto.DispatchRequestDigest(raw)
		if err != nil || got.Nonce != p.Record.Nonce || got.Phase != p.Record.Phase || got.PayloadDigest != digest || got.Replayed != replay {
			t.Fatalf("record receipt = %+v, digest %q, %v", got, digest, err)
		}
	}
}

func TestRecordProcessLaunch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps func(*testing.T, *Store, ExecutionRef, *time.Time)
	}{
		{"happy path and replay", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, r, f := processLaunches(ref)
			for _, launch := range []daemonproto.WorkerProcessRecordParams{p, r, f} {
				recordLaunch(t, s, ref, launch, nil, false)
				recordLaunch(t, s, ref, launch, nil, true)
			}
			settleUnknown(t, s, ref)
			recordLaunch(t, s, ref, f, nil, true)
		}},
		{"changed payload", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, _, _ := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			p.Host.BootID = strings.Repeat("c", 64)
			recordLaunch(t, s, ref, p, ErrConflict, false)
		}},
		{"wrong binding", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, _, _ := processLaunches(ref)
			p.Binding.ExecutionID += "-wrong"
			recordLaunch(t, s, ref, p, ErrStaleGrant, false)
		}},
		{"expired grant", func(t *testing.T, s *Store, ref ExecutionRef, now *time.Time) {
			p, _, _ := processLaunches(ref)
			*now = now.Add(time.Minute)
			recordLaunch(t, s, ref, p, ErrExpired, false)
		}},
		{"running without pending", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			_, r, _ := processLaunches(ref)
			recordLaunch(t, s, ref, r, ErrConflict, false)
		}},
		{"finished without evidence", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, _, f := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			f.Record.Evidence = nil
			recordLaunch(t, s, ref, f, ErrInvalid, false)
		}},
		{"host mismatch", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, r, _ := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			r.Host.BootID = strings.Repeat("c", 64)
			recordLaunch(t, s, ref, r, ErrProcessRecoveryOriginMismatch, false)
		}},
		{"host mismatch on another nonce", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, _, _ := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			p.Record.Nonce = "another-launch"
			p.Host.ScopeID = strings.Repeat("c", 64)
			recordLaunch(t, s, ref, p, ErrProcessRecoveryOriginMismatch, false)
		}},
		{"origin unverifiable", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, r, _ := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			r.Host.DerivationVersion = daemonproto.ProcessHostDerivationDarwinBootSessionUUID
			recordLaunch(t, s, ref, r, ErrProcessRecoveryOriginUnverifiable, false)
		}},
		{"hold freezes inventory", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, r, _ := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			settleUnknown(t, s, ref)
			recordLaunch(t, s, ref, r, ErrConflict, false)
		}},
		{"leader mismatch", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, r, f := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			recordLaunch(t, s, ref, r, nil, false)
			f.Record.Evidence.Leader.Birth = "another-birth"
			f.Record.Evidence.Owned[0] = f.Record.Evidence.Leader
			recordLaunch(t, s, ref, f, ErrConflict, false)
		}},
		{"no phase after finished", func(t *testing.T, s *Store, ref ExecutionRef, _ *time.Time) {
			p, r, f := processLaunches(ref)
			recordLaunch(t, s, ref, p, nil, false)
			recordLaunch(t, s, ref, f, nil, false)
			recordLaunch(t, s, ref, r, ErrConflict, false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, ref, now := processFixture(t)
			tc.steps(t, s, ref, now)
		})
	}
}

func TestNoEngineLaunchProofRefusedAfterLaunch(t *testing.T) {
	s, _, ref, _ := processFixture(t)
	p, _, _ := processLaunches(ref)
	recordLaunch(t, s, ref, p, nil, false)
	req := unknownTerminal(ref)
	req.Drain = &executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch}
	if _, err := s.SettleTerminal(t.Context(), req); !errors.Is(err, ErrConflict) {
		t.Fatalf("no-launch proof = %v", err)
	}
	if _, err := s.InspectTerminal(t.Context(), ref.Binding.Lease.Token, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("terminal receipt after refusal = %v", err)
	}
	settleUnknown(t, s, ref)
}

func censusInventory(t *testing.T, p daemonproto.WorkerProcessRecordParams) *daemonproto.ProcessRecoveryRecord {
	t.Helper()
	payload := struct {
		Version  int                               `json:"version"`
		Host     daemonproto.ProcessHostIdentity   `json:"host"`
		Launches []daemonproto.ProcessLaunchRecord `json:"launches"`
	}{1, p.Host, []daemonproto.ProcessLaunchRecord{p.Record}}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &daemonproto.ProcessRecoveryRecord{Version: 1, Host: p.Host, Launches: payload.Launches, Digest: digest}
}

func TestProcessRecoveryRoundTrip(t *testing.T) {
	s, reg, ref, now := processFixture(t)
	ctx := t.Context()
	p, r, f := processLaunches(ref)
	for _, launch := range []daemonproto.WorkerProcessRecordParams{p, r, f} {
		recordLaunch(t, s, ref, launch, nil, false)
	}
	settleUnknown(t, s, ref)
	h := onlyProcessHold(t, s)
	if h.HostNamespace != p.Host.ScopeID {
		t.Fatalf("hold origin = %q", h.HostNamespace)
	}
	original := censusInventory(t, f)
	begin := daemonproto.WorkerProcessRecoveryApplyParams{
		Version: 1, Action: "begin_census", HoldID: h.HoldID, ExpectedHoldRevision: 1,
		OperationID: uuid.NewString(), RecoveryDigest: original.Digest, Host: p.Host,
	}
	const principal = "recovery-owner"
	for _, tc := range []struct {
		name   string
		change func(*daemonproto.WorkerProcessRecoveryApplyParams)
		want   error
	}{
		{"stale", func(p *daemonproto.WorkerProcessRecoveryApplyParams) { p.ExpectedHoldRevision++ }, ErrConflict},
		{"host", func(p *daemonproto.WorkerProcessRecoveryApplyParams) { p.Host.BootID = strings.Repeat("c", 64) }, ErrProcessRecoveryOriginMismatch},
		{"digest", func(p *daemonproto.WorkerProcessRecoveryApplyParams) { p.RecoveryDigest = strings.Repeat("c", 64) }, ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := begin
			tc.change(&bad)
			if _, err := s.ApplyProcessRecovery(ctx, bad, principal); !errors.Is(err, tc.want) {
				t.Fatalf("begin census = %v, want %v", err, tc.want)
			}
		})
	}
	started, err := s.ApplyProcessRecovery(ctx, begin, principal)
	if err != nil || started.CensusID != begin.OperationID || started.ResultingHoldRevision != 2 || started.QueueEffect != "still_held" {
		t.Fatalf("begin receipt = %+v, %v", started, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPool(t, reg.ProjectRoot, func() time.Time { return *now })
	release := daemonproto.WorkerReleaseHoldParams{HoldID: h.HoldID, ExpectedHoldRevision: 2,
		OperationID: begin.OperationID, Reason: "duplicate operation"}
	if _, err := s.ReleaseProcessHold(ctx, release, principal, "authenticated_operator"); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-action release = %v", err)
	}
	f.Record.Evidence.DrainKnown = true
	finish := begin
	finish.Action, finish.OperationID, finish.CensusID, finish.ExpectedHoldRevision = "finish_census", uuid.NewString(), started.CensusID, 2
	finish.Observation = censusInventory(t, f)
	finish.Drain = &daemonproto.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*f.Record.Evidence}}
	// A census that replaces the retained leader does not extend the retained
	// evidence, so it cannot settle the hold.
	forged := f
	replaced := *f.Record.Evidence
	replaced.Leader.PID++
	replaced.Owned = []execproc.ProcessIdentity{replaced.Leader}
	forged.Record.Evidence = &replaced
	substituted := finish
	substituted.Observation = censusInventory(t, forged)
	substituted.Drain = &daemonproto.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{replaced}}
	if _, err := s.ApplyProcessRecovery(ctx, substituted, principal); !errors.Is(err, ErrConflict) {
		t.Fatalf("census with a substituted leader = %v", err)
	}
	if _, err := s.ApplyProcessRecovery(ctx, finish, "other-principal"); !errors.Is(err, ErrConflict) {
		t.Fatalf("finish by a different principal = %v", err)
	}
	settled, err := s.ApplyProcessRecovery(ctx, finish, principal)
	if err != nil || settled.State != "proven_drained" || settled.QueueEffect != "not_runnable" || settled.ResultingHoldRevision != 3 {
		t.Fatalf("finish receipt = %+v, %v", settled, err)
	}
	if h := onlyProcessHold(t, s); h.CapacityState != "proven_drained" || h.MaterialState != "proven_drained" || h.Release != nil || h.Drain.State != "proven_drained" {
		t.Fatalf("proven hold = %+v", h)
	}
	next := enqueueRouted(t, s, "after-proof", "local", "engine", 1)
	if offer := mustOffer(t, s, reg, "capacity-after-proof"); offer.Run.RunID != next.RunID {
		t.Fatal("proven drain did not free worker capacity")
	}
	for _, req := range []daemonproto.WorkerProcessRecoveryApplyParams{begin, finish} {
		replay, err := s.ApplyProcessRecovery(ctx, req, principal)
		if err != nil || !replay.Replayed || replay.OperationID != req.OperationID {
			t.Fatalf("replay of %s = %+v, %v", req.Action, replay, err)
		}
		read := req
		read.Action, read.RecoveryDigest, read.CensusID, read.Observation, read.Drain = "read_receipt", "", "", nil, nil
		receipt, err := s.ApplyProcessRecovery(ctx, read, principal)
		if err != nil || !receipt.Replayed || receipt.Action != req.Action {
			t.Fatalf("read %s receipt = %+v, %v", req.Action, receipt, err)
		}
		read.Host.BootID = strings.Repeat("d", 64)
		if _, err := s.ApplyProcessRecovery(ctx, read, principal); !errors.Is(err, ErrProcessRecoveryOriginMismatch) {
			t.Fatalf("read receipt from wrong host = %v", err)
		}
	}
}

func TestUnknownCensusBecomesNextRecoveryInventory(t *testing.T) {
	s, reg, ref, _ := processFixture(t)
	ctx := t.Context()
	p, _, f := processLaunches(ref)
	recordLaunch(t, s, ref, p, nil, false)
	recordLaunch(t, s, ref, f, nil, false)
	settleUnknown(t, s, ref)
	h := onlyProcessHold(t, s)
	const principal = "recovery-owner"
	begin := daemonproto.WorkerProcessRecoveryApplyParams{
		Version: 1, Action: "begin_census", HoldID: h.HoldID, ExpectedHoldRevision: 1,
		OperationID: uuid.NewString(), RecoveryDigest: censusInventory(t, f).Digest, Host: p.Host,
	}
	if _, err := s.ApplyProcessRecovery(ctx, begin, principal); err != nil {
		t.Fatal(err)
	}
	next := begin
	next.OperationID, next.ExpectedHoldRevision = uuid.NewString(), 2
	if _, err := s.ApplyProcessRecovery(ctx, next, principal); !errors.Is(err, ErrConflict) {
		t.Fatalf("second pending census = %v", err)
	}
	f.Record.Uncertainty = "snapshot_unavailable"
	*f.Record.OutageCount = 1
	finish := begin
	finish.Action, finish.OperationID, finish.CensusID, finish.ExpectedHoldRevision = "finish_census", uuid.NewString(), begin.OperationID, 2
	finish.Observation = censusInventory(t, f)
	finish.Drain = &daemonproto.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*f.Record.Evidence}}
	receipt, err := s.ApplyProcessRecovery(ctx, finish, principal)
	if err != nil || receipt.State != "held_unknown" || receipt.ResultingHoldRevision != 3 || receipt.QueueEffect != "still_held" {
		t.Fatalf("unknown census = %+v, %v", receipt, err)
	}
	if h := onlyProcessHold(t, s); h.CapacityState != "held" || h.MaterialState != "held" || h.Revision != 3 {
		t.Fatalf("unknown census released hold: %+v", h)
	}
	if _, err := s.AcquireNext(ctx, offerRequest(reg, "still-held")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unknown census freed capacity: %v", err)
	}
	next.ExpectedHoldRevision = 3
	if _, err := s.ApplyProcessRecovery(ctx, next, principal); !errors.Is(err, ErrConflict) {
		t.Fatalf("second census accepted superseded inventory: %v", err)
	}
	next.RecoveryDigest = finish.Observation.Digest
	if _, err := s.ApplyProcessRecovery(ctx, next, principal); err != nil {
		t.Fatal(err)
	}
	release := daemonproto.WorkerReleaseHoldParams{
		HoldID: h.HoldID, ExpectedHoldRevision: 4, OperationID: uuid.NewString(), Reason: "release after unknown census",
	}
	if _, err := s.ReleaseProcessHold(ctx, release, principal, "authenticated_operator"); err != nil {
		t.Fatal(err)
	}
	read := daemonproto.WorkerProcessRecoveryApplyParams{
		Version: 1, Action: "read_receipt", HoldID: h.HoldID, ExpectedHoldRevision: 4, OperationID: release.OperationID, Host: p.Host,
	}
	if _, err := s.ApplyProcessRecovery(ctx, read, principal); !errors.Is(err, ErrConflict) {
		t.Fatalf("recovery read reused release operation ID: %v", err)
	}
	read.OperationID = uuid.NewString()
	if _, err := s.ApplyProcessRecovery(ctx, read, principal); !errors.Is(err, ErrProcessRecoveryReceiptNotFound) {
		t.Fatalf("missing recovery receipt = %v", err)
	}
}

func TestReleaseOfLeasedHoldRequeuesWithWorktreeRetained(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, func() time.Time { return testTime })
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, s, reg)
	ctx := t.Context()
	worktree := filepath.Join(root, "execution-worktree")
	req := enqueueInput("leased-hold")
	req.RequiredEngine = "engine"
	req.Request, _ = json.Marshal(struct {
		Contract executor.TaskContract `json:"contract"`
	}{executor.TaskContract{WorktreePath: worktree}})
	run, err := s.BeginAdmission(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishAdmission(ctx, run.AdmissionRef()); err != nil {
		t.Fatal(err)
	}
	offer := mustOffer(t, s, reg, "initial")
	// Seed the leased hold shape for the shared insertion path.
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		return insertProcessHold(ctx, conn, offer, nil, timefmt.Format(testTime))
	})
	if err != nil {
		t.Fatal(err)
	}
	h := onlyProcessHold(t, s)
	if h.MaterialRoot != worktree {
		t.Fatalf("material root = %q, want worktree %q", h.MaterialRoot, worktree)
	}
	receipt, err := s.ReleaseProcessHold(ctx, daemonproto.WorkerReleaseHoldParams{
		HoldID: h.HoldID, ExpectedHoldRevision: h.Revision, OperationID: uuid.NewString(), Reason: "waive capacity",
	}, "operator", "authenticated_operator")
	if err != nil || receipt.Audit.QueueEffect != "requeued" {
		t.Fatalf("release of leased hold = %+v, %v", receipt, err)
	}
	run, err = s.GetRun(ctx, run.RowKey)
	if err != nil || run.Status != "pending" {
		t.Fatalf("run after release = %q, %v", run.Status, err)
	}
	if next := mustOffer(t, s, reg, "after-release"); next.Run.RowKey != run.RowKey || next.Grant.Generation != offer.Grant.Generation+1 {
		t.Fatal("released run did not receive a successor grant")
	}
	if after := onlyProcessHold(t, s); !auditedRelease(after) || after.MaterialState != "held" || after.MaterialRoot != worktree {
		t.Fatalf("retained material after release = %+v", after)
	}
}

func TestReleaseHoldReportsAnotherHoldForSameTask(t *testing.T) {
	s, reg, ref, _ := processFixture(t)
	ctx := t.Context()
	settleUnknown(t, s, ref)
	first := onlyProcessHold(t, s)
	second := testRegistration(reg.ProjectRoot, "other-worker", 1)
	registerPoolWorker(t, s, second)
	enqueueRouted(t, s, "another-occurrence", "local", "engine", 1)
	settleUnknown(t, s, mustOffer(t, s, second, "another").ExecutionRef(second.ProjectRoot))
	receipt, err := s.ReleaseProcessHold(ctx, daemonproto.WorkerReleaseHoldParams{
		HoldID: first.HoldID, ExpectedHoldRevision: first.Revision, OperationID: uuid.NewString(), Reason: "waive one slot",
	}, "operator", "authenticated_operator")
	if err != nil || receipt.Audit.QueueEffect != "still_held" {
		t.Fatalf("release with sibling hold = %+v, %v", receipt, err)
	}
	enqueueRouted(t, s, "other-work", "local", "engine", 1)
	if _, err := s.AcquireNext(ctx, offerRequest(second, "still-held")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("release freed sibling capacity: %v", err)
	}
	mustOffer(t, s, reg, "freed")
}
