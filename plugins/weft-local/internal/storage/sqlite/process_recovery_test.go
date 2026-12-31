package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type testedProcessRecovery interface {
	RecordProcessLaunch(context.Context, public.WorkerProcessRecordParams, string, string, string, time.Time) (public.WorkerProcessRecordResult, error)
	ApplyProcessRecovery(context.Context, public.WorkerProcessRecoveryApplyParams, string, func() time.Time, storage.SchedulerDispatchRelease) (public.WorkerProcessRecoveryApplyResult, error)
}

func recoveryTestHost() public.ProcessHostIdentity {
	return public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
}
func recoveryTestApply(t *testing.T, s *SQLiteStore, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
	t.Helper()
	var result public.WorkerProcessRecoveryApplyResult
	err := s.WithTx(t.Context(), func(tx storage.Store) error {
		port, ok := tx.(testedProcessRecovery)
		if !ok {
			return errors.New("missing process recovery writer")
		}
		var err error
		result, err = port.ApplyProcessRecovery(t.Context(), p, "uid:123", time.Now, nil)
		return err
	})
	return result, err
}
func recoveryTestRecord(t *testing.T, s *SQLiteStore, h storage.ProcessHold, p public.WorkerProcessRecordParams) public.WorkerProcessRecordResult {
	t.Helper()
	var result public.WorkerProcessRecordResult
	ctx := executor.WithLeaseBinding(t.Context(), p.Binding)
	if err := s.WithTx(ctx, func(tx storage.Store) error {
		port, ok := tx.(testedProcessRecovery)
		if !ok {
			return errors.New("missing process recovery writer")
		}
		var err error
		result, err = port.RecordProcessLaunch(ctx, p, h.QueueID, h.WorkerID, h.Root, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return result
}
func recoveryTestFixture(t *testing.T) (*SQLiteStore, storage.ProcessHold, public.ProcessRecoveryRecord) {
	t.Helper()
	return recoveryTestFixtureWithEvidence(t, execproc.ProcessEvidence{Nonce: "launch", NotStarted: true, DrainKnown: true})
}

func recoveryTestFixtureWithEvidence(t *testing.T, evidence execproc.ProcessEvidence) (*SQLiteStore, storage.ProcessHold, public.ProcessRecoveryRecord) {
	t.Helper()
	s, ctx, h := processHoldFixture(t)
	host := recoveryTestHost()
	raw, _ := json.Marshal(host)
	if _, err := s.DB().Exec("UPDATE task_queue SET process_drain_version=1,process_host_json=?,lease_expires_at='2099-01-01T00:00:00.000000000Z' WHERE id=?", string(raw), h.QueueID); err != nil {
		t.Fatal(err)
	}
	run := poolidentity.Binding(h.Lease.Token, h.Lease.Generation)
	run.RunID, run.Attempt = h.RunID, h.Attempt
	input := runQueueInput()
	input.TaskID, input.ProjectRoot = h.TaskID, h.Root
	input.Run.RunID, input.Run.DispatchedAt = h.RunID, run.DispatchedAt
	digest, err := admissionDigest(input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec("UPDATE task_queue SET admission_key=?,admission_digest=?,dispatched_at=?,task_spec=? WHERE id=?", input.AdmissionKey, digest, formatTime(run.DispatchedAt), []byte(input.RawPayload), h.QueueID); err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{TaskID: h.TaskID, ExecutionID: h.ExecutionID, Lease: h.Lease, Run: run}
	p := public.WorkerProcessRecordParams{Version: 1, Host: host, Binding: binding, Record: public.ProcessLaunchRecord{Nonce: "launch", Phase: "launch_pending"}}
	first := recoveryTestRecord(t, s, h, p)
	if first.Replayed {
		t.Fatal("new record replayed")
	}
	if !recoveryTestRecord(t, s, h, p).Replayed {
		t.Fatal("exact phase retry did not replay")
	}
	count := uint64(0)
	p.Record = public.ProcessLaunchRecord{Nonce: "launch", Phase: "finished", Evidence: &evidence, Uncertainty: "none", OutageCount: &count}
	recoveryTestRecord(t, s, h, p)
	preserveProcessHold(t, s, ctx, h)
	var recordRaw string
	if err := s.DB().QueryRow("SELECT recovery_record_json FROM worker_process_holds WHERE hold_id=?", h.ID).Scan(&recordRaw); err != nil {
		t.Fatal("hold did not freeze launch inventory", err)
	}
	record, err := public.DecodeProcessRecoveryRecord([]byte(recordRaw))
	if err != nil {
		t.Fatal(err)
	}
	return s, h, record
}
func TestProcessRecoveryKeepsHoldAfterScopeChange(t *testing.T) {
	s, h, record := recoveryTestFixture(t)
	ctx := t.Context()
	p := public.WorkerProcessRecoveryApplyParams{
		Version: public.ProcessDrainRecoveryVersion, Action: "begin_census", HoldID: h.ID,
		ExpectedHoldRevision: 1, OperationID: uuid.NewString(), Host: record.Host, RecoveryDigest: record.Digest,
	}
	p.Host.ScopeID = strings.Repeat("c", 64)
	if _, err := recoveryTestApply(t, s, p); !errors.Is(err, storage.ErrProcessRecoveryOriginMismatch) {
		t.Fatalf("changed scope did not refuse census admission: %v", err)
	}
	saved, err := s.GetProcessHold(ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Revision != p.ExpectedHoldRevision || saved.WorkerID != h.WorkerID ||
		saved.Provider != h.Provider || saved.RetirementGeneration != h.Lease.Generation ||
		!reflect.DeepEqual(saved.Recovery, &record) || saved.CapacityState != "held" ||
		saved.MaterialState != "unknown" || saved.PendingCensusID != "" || saved.Release != nil {
		t.Fatal("scope refusal changed the retained hold or admitted a census")
	}
	var censusOwner, releaseAudit string
	if err := s.DB().QueryRowContext(ctx, `SELECT COALESCE(pending_census_principal,''),
		COALESCE(release_audit_id,'') FROM worker_process_holds WHERE hold_id=?`, h.ID).Scan(&censusOwner, &releaseAudit); err != nil {
		t.Fatal(err)
	}
	if censusOwner != "" || releaseAudit != "" {
		t.Fatal("scope refusal recorded a census owner or release audit")
	}
	var receipts int
	if err := s.DB().QueryRowContext(ctx, "SELECT count(*) FROM worker_process_recovery_operations").Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("scope refusal wrote a recovery receipt: count=%d, error=%v", receipts, err)
	}

	successor := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "successor", h.Root, []string{"engine"})
	if err := successor.ConfigureLeaseClock(time.Minute, func() time.Time {
		return time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	}); err != nil {
		t.Fatal(err)
	}
	if grant, err := successor.LeaseTask(ctx); grant != nil || !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("scope refusal made the expired queue row eligible: %v", err)
	}
	original := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), h.WorkerID, h.Root, nil)
	if err := original.ConfigureProcessDrainPolicy(h.Provider, 1); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	capacity := original.processCapacityAvailable(ctx, tx)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(capacity, ErrQueueEmpty) {
		t.Fatalf("scope refusal freed the original worker's capacity: %v", capacity)
	}

	p.Host = record.Host
	admission, err := recoveryTestApply(t, s, p)
	if err != nil || admission.CensusID != p.OperationID ||
		admission.ResultingHoldRevision != p.ExpectedHoldRevision+1 || admission.QueueEffect != "still_held" {
		t.Fatalf("original scope did not admit the census: %+v, %v", admission, err)
	}
}

func TestProcessRecoveryRecordAndCensusResolution(t *testing.T) {
	s, h, record := recoveryTestFixture(t)
	p := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
	begin, err := recoveryTestApply(t, s, p)
	if err != nil {
		t.Fatal(err)
	}
	if begin.ResultingHoldRevision != 2 || begin.State != "held_unknown" {
		t.Fatal("invalid admission", begin)
	}
	replay, err := recoveryTestApply(t, s, p)
	if err != nil || !replay.Replayed {
		t.Fatal("begin retry", err)
	}
	p.Action, p.OperationID, p.CensusID, p.ExpectedHoldRevision = "finish_census", uuid.NewString(), p.OperationID, 2
	p.Observation = &record
	p.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}}
	finish, err := recoveryTestApply(t, s, p)
	if err != nil {
		t.Fatal(err)
	}
	if finish.State != "proven_drained" || finish.ResultingHoldRevision != 3 {
		t.Fatal("proof did not resolve hold", finish)
	}
	if _, err = public.DecodeWorkerProcessRecoveryApplyResult(mustRecoveryJSON(t, finish)); err != nil {
		t.Fatal(err)
	}
	if _, err = releaseProcessTest(t, s, public.WorkerReleaseHoldParams{HoldID: h.ID, ExpectedHoldRevision: 2, OperationID: uuid.NewString(), Reason: "stale release"}, "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("release won after census", err)
	}
	if again, err := recoveryTestApply(t, s, p); err != nil || !again.Replayed {
		t.Fatal("finish receipt retry", err)
	}
	read := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "read_receipt", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: begin.OperationID, Host: record.Host}
	if old, err := recoveryTestApply(t, s, read); err != nil || !old.Replayed || old.ResultingHoldRevision != 2 {
		t.Fatal("historical begin receipt lost", err)
	}
	if _, err = releaseProcessTest(t, s, public.WorkerReleaseHoldParams{HoldID: h.ID, ExpectedHoldRevision: 3, OperationID: begin.OperationID, Reason: "collision"}, "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("cross-kind UUID accepted", err)
	}
}
func mustRecoveryJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func TestProcessRecoveryHistoricalHoldRefusesCensus(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	p := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: strings.Repeat("c", 64), Host: recoveryTestHost()}
	if _, err := recoveryTestApply(t, s, p); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("historical hold census refusal", err)
	}
	count := uint64(0)
	record := public.ProcessRecoveryRecord{Version: 1, Host: p.Host, Launches: []public.ProcessLaunchRecord{{Nonce: "invented", Phase: "finished", Uncertainty: "none", OutageCount: &count, Evidence: &execproc.ProcessEvidence{Nonce: "invented", NotStarted: true, DrainKnown: true}}}}
	record.Digest, _ = processRecoveryRecordDigest(record)
	p.Action, p.OperationID, p.CensusID = "finish_census", uuid.NewString(), uuid.NewString()
	p.Observation = &record
	p.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}}
	if _, err := recoveryTestApply(t, s, p); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("historical hold accepted invented finish proof", err)
	}
	var receipts int
	if err := s.DB().QueryRow("SELECT count(*) FROM worker_process_recovery_operations").Scan(&receipts); err != nil || receipts != 0 {
		t.Fatal("historical refusal reserved a receipt", err)
	}
}
func TestProcessRecoveryAcquireExpiryRedeliveryGenerationFence(t *testing.T) {
	for _, arm := range []string{"expiry_same_generation", "queue_only_fault", "retirement_advance"} {
		t.Run(arm, func(t *testing.T) {
			s, h, record := recoveryTestFixture(t)
			clock := time.Date(2098, 1, 1, 0, 0, 0, 0, time.UTC)
			leaser := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "successor", h.Root, []string{"engine"})
			if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return clock }); err != nil {
				t.Fatal(err)
			}
			p := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
			if _, err := recoveryTestApply(t, s, p); err != nil {
				t.Fatal(err)
			}
			p.Action, p.OperationID, p.CensusID, p.ExpectedHoldRevision = "finish_census", uuid.NewString(), p.OperationID, 2
			p.Observation = &record
			p.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}}
			ready, proceed := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			go func() { close(ready); <-proceed; _, err := recoveryTestApply(t, s, p); done <- err }()
			<-ready
			clock = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
			if grant, err := leaser.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) || grant != nil {
				close(proceed)
				<-done
				t.Fatal("held task admitted redelivery", err)
			}
			if arm != "expiry_same_generation" {
				// These test-only faults isolate both comparisons. The retirement arm
				// reproduces cancellation's paired advance without changing original g0.
				if err := s.WithTx(t.Context(), func(store storage.Store) error {
					tx := store.(*txStore)
					if err := reserveLeaseWriter(t.Context(), tx.tx); err != nil {
						return err
					}
					if _, err := tx.tx.Exec("UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?", h.QueueID); err != nil {
						return err
					}
					if arm == "retirement_advance" {
						_, err := tx.tx.Exec("UPDATE worker_process_holds SET retirement_generation=retirement_generation+1 WHERE hold_id=?", h.ID)
						return err
					}
					return nil
				}); err != nil {
					close(proceed)
					<-done
					t.Fatal(err)
				}
			}
			close(proceed)
			err := <-done
			if arm == "expiry_same_generation" {
				if err != nil {
					t.Fatal("same-generation expiry refused proof", err)
				}
				return
			}
			if !errors.Is(err, storage.ErrProcessHoldConflict) {
				t.Fatal("stale generation cleared hold", err)
			}
			saved, e := s.GetProcessHold(t.Context(), h.ID)
			if e != nil || saved.Revision != 2 || saved.CapacityState != "held" || saved.PendingCensusID != p.CensusID {
				t.Fatal("stale generation mutated hold", e)
			}
			var n int
			if e = s.DB().QueryRow("SELECT count(*) FROM worker_process_recovery_operations WHERE operation_id=?", p.OperationID).Scan(&n); e != nil || n != 0 {
				t.Fatal("stale generation wrote receipt", e)
			}
		})
	}
}

func TestProcessRecoveryReceiptsSurviveLaterCampaign(t *testing.T) {
	s, h, record := recoveryTestFixture(t)
	begin := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
	if _, err := recoveryTestApply(t, s, begin); err != nil {
		t.Fatal(err)
	}
	finish := begin
	finish.Action, finish.OperationID, finish.CensusID, finish.ExpectedHoldRevision = "finish_census", uuid.NewString(), begin.OperationID, 2
	finish.Observation = &record
	finish.Drain = &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}}
	saved, err := recoveryTestApply(t, s, finish)
	if err != nil {
		t.Fatal(err)
	}
	begin.ExpectedHoldRevision, begin.OperationID = 3, uuid.NewString()
	if _, err = recoveryTestApply(t, s, begin); err != nil {
		t.Fatal(err)
	}
	positive := finish
	positive.OperationID, positive.CensusID, positive.ExpectedHoldRevision = uuid.NewString(), begin.OperationID, 4
	positive.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: finish.Drain.Evidence}
	if _, err = recoveryTestApply(t, s, positive); err != nil {
		t.Fatal(err)
	}
	finish.Drain = positive.Drain
	replay, err := recoveryTestApply(t, s, finish)
	if err != nil || !replay.Replayed || replay.State != "held_unknown" || replay.ProofDigest != saved.ProofDigest || replay.Drain.State != "unknown" {
		t.Fatal("later proof replaced earlier accepted receipt", err)
	}
}

func TestProcessRecoveryCensusAndReleaseCAS(t *testing.T) {
	for _, winner := range []string{"census", "release"} {
		t.Run(winner, func(t *testing.T) {
			s, h, record := recoveryTestFixture(t)
			other, err := New(s.dbPath, s.projectRoot, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Close() }()
			begin := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
			if _, err = recoveryTestApply(t, s, begin); err != nil {
				t.Fatal(err)
			}
			finish := begin
			finish.Action, finish.OperationID, finish.CensusID, finish.ExpectedHoldRevision = "finish_census", uuid.NewString(), begin.OperationID, 2
			finish.Observation = &record
			finish.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}}
			release := releaseIntent(h.ID)
			release.ExpectedHoldRevision = 2
			census := func(store *SQLiteStore) error { _, err := recoveryTestApply(t, store, finish); return err }
			waive := func(store *SQLiteStore) error {
				_, err := releaseProcessTest(t, store, release, "uid:123", nil)
				return err
			}
			first, second := census, waive
			if winner == "release" {
				first, second = waive, census
			}
			ready, goLoser := make(chan struct{}), make(chan struct{})
			loser := make(chan error, 1)
			go func() { close(ready); <-goLoser; loser <- second(other) }()
			<-ready
			err = first(s)
			close(goLoser)
			lost := <-loser
			if err != nil || !errors.Is(lost, storage.ErrProcessHoldConflict) {
				t.Fatal("census/release did not apply exactly once", err, lost)
			}
			hold, err := s.GetProcessHold(t.Context(), h.ID)
			if err != nil || hold.Revision != 3 || hold.PendingCensusID != "" {
				t.Fatal("resolution CAS state", err)
			}
			var n int
			if err = s.DB().QueryRow("SELECT count(*) FROM worker_process_recovery_operations WHERE action='finish_census'").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if winner == "census" && (hold.CapacityState != "proven_drained" || hold.Release != nil || n != 1) || winner == "release" && (hold.CapacityState != "operator_released_unproven" || hold.Release == nil || n != 0) {
				t.Fatal("loser wrote resolution receipt or changed winner")
			}
		})
	}
}

func TestProcessRecoveryTransitionRetainedIdentity(t *testing.T) {
	count := uint64(0)
	leader := execproc.ProcessIdentity{PID: 4100, Group: 4100, Birth: "leader-birth", Nonce: "launch"}
	child := execproc.ProcessIdentity{PID: 4200, ParentPID: 4100, Group: 4100, Birth: "child-birth", Nonce: "launch"}
	record := func(owned ...execproc.ProcessIdentity) public.ProcessRecoveryRecord {
		return public.ProcessRecoveryRecord{Version: 1, Host: recoveryTestHost(), Launches: []public.ProcessLaunchRecord{{Nonce: "launch", Phase: "finished", Uncertainty: "none", OutageCount: &count, Evidence: &execproc.ProcessEvidence{Nonce: "launch", Leader: leader, Owned: owned, Joined: true, DrainKnown: true}}}}
	}
	reused := child
	reused.Birth = "replacement-birth"
	zombie := child
	zombie.Zombie = true
	for _, tc := range []struct {
		name string
		next public.ProcessRecoveryRecord
		want bool
	}{
		{"same_identity_accepted", record(leader, child), true},
		{"zombie_state_accepted", record(leader, zombie), true},
		{"reused_pid_refused", record(leader, reused), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recoveryTransition(record(leader, child), tc.next); got != tc.want {
				t.Fatalf("recoveryTransition = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProcessRecoveryKeepsPreUpgradeDarwinLiveHold(t *testing.T) {
	live, err := procidentity.Capture(t.Context(), os.Getpid())
	if err != nil {
		t.Fatal("capture live test process", err)
	}
	leader := execproc.ProcessIdentity{PID: 2, Group: 2, Birth: "joined-leader", Nonce: "launch"}
	child := execproc.ProcessIdentity{PID: os.Getpid(), ParentPID: leader.PID, Group: leader.Group, Birth: formatTime(live.StartedAt), Nonce: "launch"}
	evidence := execproc.ProcessEvidence{Nonce: "launch", Leader: leader, Owned: []execproc.ProcessIdentity{leader, child}, Joined: true}
	base, h, record := recoveryTestFixtureWithEvidence(t, evidence)
	dbPath := base.dbPath
	if err := base.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(dbPath, h.Root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	current := record.Host
	current.DerivationVersion = public.ProcessHostDerivationDarwinBootSessionUUID
	if raw := mustRecoveryJSON(t, record.Host); strings.Contains(string(raw), "derivation_version") {
		t.Fatal("historical identity lost its original shape")
	}
	p := public.WorkerProcessRecoveryApplyParams{
		Version: public.ProcessDrainRecoveryVersion, Action: "begin_census", HoldID: h.ID,
		ExpectedHoldRevision: 1, OperationID: uuid.NewString(), Host: current, RecoveryDigest: record.Digest,
	}
	requireUnverifiable := func(p public.WorkerProcessRecoveryApplyParams) {
		t.Helper()
		if _, err := recoveryTestApply(t, s, p); err == nil || err.Error() != "process recovery origin unverifiable" {
			t.Fatalf("%s did not refuse unverifiable origin: %v", p.Action, err)
		}
	}
	requireUnverifiable(p)
	current.BootID = strings.Repeat("c", 64)
	p.Host = current
	requireUnverifiable(p)
	checkHold := func(revision uint64, pending string, operationCount int) {
		t.Helper()
		saved, err := s.GetProcessHold(t.Context(), h.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Revision != revision || saved.RetirementGeneration != h.Lease.Generation ||
			saved.CapacityState != "held" || saved.MaterialState != "unknown" || saved.PendingCensusID != pending ||
			!reflect.DeepEqual(saved.Recovery, &record) {
			t.Fatalf("legacy obligation changed: revision=%d capacity=%q material=%q pending=%q", saved.Revision, saved.CapacityState, saved.MaterialState, saved.PendingCensusID)
		}
		var count int
		if err := s.DB().QueryRow("SELECT count(*) FROM worker_process_recovery_operations").Scan(&count); err != nil || count != operationCount {
			t.Fatalf("legacy refusal changed receipt count: %d, %v", count, err)
		}
	}
	checkHold(1, "", 0)

	// Reproduce a begin that was committed by the old binary before upgrade.
	old := p
	old.Host = record.Host
	if _, err := recoveryTestApply(t, s, old); err != nil {
		t.Fatal("seed pre-upgrade begin", err)
	}
	requireUnverifiable(p)
	read := p
	read.Action, read.RecoveryDigest = "read_receipt", ""
	requireUnverifiable(read)
	finish := p
	finish.Action, finish.ExpectedHoldRevision, finish.OperationID, finish.CensusID = "finish_census", 2, uuid.NewString(), old.OperationID
	proposed := record
	proof := evidence
	proof.Owned = []execproc.ProcessIdentity{leader}
	proof.DrainKnown = true
	proposed.Host = current
	proposed.Launches = append([]public.ProcessLaunchRecord(nil), proposed.Launches...)
	proposed.Launches[0].Evidence = &proof
	proposed.Digest, err = processRecoveryRecordDigest(proposed)
	if err != nil {
		t.Fatal(err)
	}
	finish.Observation = &proposed
	finish.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{proof}}
	requireUnverifiable(finish)
	checkHold(2, old.OperationID, 1)

	leaser := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), h.WorkerID, h.Root, nil)
	if err := leaser.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	capacity := leaser.processCapacityAvailable(t.Context(), tx)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(capacity, ErrQueueEmpty) {
		t.Fatalf("legacy hold did not occupy the worker slot: %v", capacity)
	}

	waiver := releaseIntent(h.ID)
	waiver.ExpectedHoldRevision = 2
	r, err := releaseProcessTest(t, s, waiver, "uid:123", nil)
	if err != nil || r.Audit.Disposition != "operator_released_unproven" || r.Audit.Snapshot.FreshCensusState != "unavailable" {
		t.Fatalf("audited release failed: %v", err)
	}
	saved, err := s.GetProcessHold(t.Context(), h.ID)
	if err != nil || saved.CapacityState != "operator_released_unproven" || saved.MaterialState != "unknown" || !reflect.DeepEqual(saved.Recovery, &record) {
		t.Fatalf("waiver changed retained process evidence: %v", err)
	}
	stillLive, err := procidentity.Capture(t.Context(), child.PID)
	if err != nil || !stillLive.StartedAt.Equal(live.StartedAt) {
		t.Fatalf("fixture process did not remain live across refusal and waiver: %v", err)
	}
}

func TestProcessRecoveryRejectsIncompatibleLaunchOrigins(t *testing.T) {
	s, _, h := processHoldFixture(t)
	legacy := recoveryTestHost()
	run := poolidentity.Binding(h.Lease.Token, h.Lease.Generation)
	run.RunID, run.Attempt = h.RunID, h.Attempt
	p := public.WorkerProcessRecordParams{
		Version: public.ProcessDrainRecoveryVersion, Host: legacy,
		Binding: executor.LeaseBinding{TaskID: h.TaskID, ExecutionID: h.ExecutionID, Lease: h.Lease, Run: run},
		Record:  public.ProcessLaunchRecord{Nonce: "launch", Phase: "launch_pending"},
	}
	setGrantHost := func(origin public.ProcessHostIdentity) {
		t.Helper()
		if _, err := s.DB().Exec(
			"UPDATE task_queue SET process_drain_version=1,process_host_json=?,lease_expires_at='2099-01-01T00:00:00.000000000Z' WHERE id=?",
			string(mustRecoveryJSON(t, origin)), h.QueueID,
		); err != nil {
			t.Fatal(err)
		}
	}
	setGrantHost(legacy)
	current := legacy
	current.DerivationVersion = public.ProcessHostDerivationDarwinBootSessionUUID
	refused := func(p public.WorkerProcessRecordParams) {
		t.Helper()
		ctx := executor.WithLeaseBinding(t.Context(), p.Binding)
		err := s.WithTx(ctx, func(tx storage.Store) error {
			_, err := tx.(testedProcessRecovery).RecordProcessLaunch(ctx, p, h.QueueID, h.WorkerID, h.Root, time.Now())
			return err
		})
		if !errors.Is(err, storage.ErrProcessRecoveryOriginUnverifiable) {
			t.Fatalf("%s did not refuse unverifiable origin: %v", p.Record.Phase, err)
		}
	}
	incompatible := p
	incompatible.Host = current
	refused(incompatible)
	recoveryTestRecord(t, s, h, p)

	// A stored pending phase is a second fence if it disagrees with the grant.
	setGrantHost(current)
	leader := execproc.ProcessIdentity{PID: 42, Group: 42, Birth: "fixture-birth", Nonce: p.Record.Nonce}
	incompatible.Record.Phase = "running"
	incompatible.Record.Evidence = &execproc.ProcessEvidence{Nonce: leader.Nonce, Leader: leader, Owned: []execproc.ProcessIdentity{leader}}
	refused(incompatible)

	var phaseCount int
	if err := s.DB().QueryRow("SELECT count(*) FROM worker_process_launches").Scan(&phaseCount); err != nil || phaseCount != 1 {
		t.Fatalf("refusal changed launch inventory: %d, %v", phaseCount, err)
	}
}

// TestProcessRecoveryLeaseExpiryComparesInstantAcrossLegacySpellings covers the
// two legacy spellings task_queue.lease_expires_at can still hold in a migrated
// store. The schema (schema.go) and migrateV22ToV23 declare it as an
// unconstrained DATETIME; migrateV40ToV41 explicitly excludes task_queue, and no
// later migration rewrites or constrains the column. Both spellings are the
// whole-second forms accepted by normalizedQueueExpiry and parseQueueReadTime.
// Each subtest chooses an instant whose chronological order disagrees with the
// raw text comparison.
func TestProcessRecoveryLeaseExpiryComparesInstantAcrossLegacySpellings(t *testing.T) {
	host := recoveryTestHost()
	expiry := time.Date(2026, 12, 21, 8, 20, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		spelling   string
		source     string
		at         time.Time
		wantActive bool
	}{
		{
			name:     "sqlite_datetime_space_seconds",
			spelling: "2026-12-21 08:20:00",
			// schema.go / migrateV22ToV23 DATETIME, excluded by migrateV40ToV41;
			// SQLite's datetime('now', ...) whole-second representation.
			source:     "schema task_queue DATETIME / migrateV22ToV23; migrateV40ToV41 excludes task_queue; SQLite datetime('now') space-separated whole seconds",
			at:         expiry.Add(-time.Second), // live in instant order, but ' ' < 'T' makes raw text sort before the bound
			wantActive: true,
		},
		{
			name:     "rfc3339_whole_second_z",
			spelling: "2026-12-21T08:20:00Z",
			// schema.go / migrateV22ToV23 DATETIME, excluded by migrateV40ToV41;
			// whole-second RFC3339 spelling decoded by queue_read.go and normalizedQueueExpiry.
			source:     "schema task_queue DATETIME / migrateV22ToV23; migrateV40ToV41 excludes task_queue; whole-second RFC3339 form accepted by parseQueueReadTime and normalizedQueueExpiry",
			at:         expiry.Add(500 * time.Millisecond), // expired in instant order, but 'Z' > '.' makes raw text sort after the bound
			wantActive: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, h := processHoldFixture(t)
			rawHost, err := json.Marshal(host)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().Exec(
				"UPDATE task_queue SET process_drain_version=1,process_host_json=?,lease_expires_at=? WHERE id=?",
				string(rawHost), tc.spelling, h.QueueID,
			); err != nil {
				t.Fatal(err)
			}
			var stored string
			if err := s.DB().QueryRow("SELECT CAST(lease_expires_at AS TEXT) FROM task_queue WHERE id=?", h.QueueID).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != tc.spelling {
				t.Fatalf("stored spelling = %q, want %q", stored, tc.spelling)
			}
			bound := formatTime(tc.at)
			var rawActive, normalizedActive bool
			if err := s.DB().QueryRow(
				"SELECT CAST(lease_expires_at AS TEXT)>?, "+normalizedQueueExpiry("lease_expires_at")+">? FROM task_queue WHERE id=?",
				bound, bound, h.QueueID,
			).Scan(&rawActive, &normalizedActive); err != nil {
				t.Fatal(err)
			}
			if rawActive == tc.wantActive || normalizedActive != tc.wantActive {
				t.Fatalf("fixture did not separate raw (%t) and normalized (%t) from instant (%t)", rawActive, normalizedActive, tc.wantActive)
			}
			run := poolidentity.Binding(h.Lease.Token, h.Lease.Generation)
			run.RunID, run.Attempt = h.RunID, h.Attempt
			p := public.WorkerProcessRecordParams{
				Version: public.ProcessDrainRecoveryVersion, Host: host,
				Binding: executor.LeaseBinding{TaskID: h.TaskID, ExecutionID: h.ExecutionID, Lease: h.Lease, Run: run},
				Record:  public.ProcessLaunchRecord{Nonce: "launch", Phase: "launch_pending"},
			}
			ctx := executor.WithLeaseBinding(t.Context(), p.Binding)
			err = s.WithTx(ctx, func(tx storage.Store) error {
				_, err := tx.(testedProcessRecovery).RecordProcessLaunch(ctx, p, h.QueueID, h.WorkerID, h.Root, tc.at)
				return err
			})
			if tc.wantActive {
				if err != nil {
					t.Fatalf("live legacy lease %q (%s) refused launch: %v", tc.spelling, tc.source, err)
				}
				return
			}
			if !errors.Is(err, storage.ErrProcessHoldFence) {
				t.Fatalf("expired legacy lease %q (%s) admitted launch: %v", tc.spelling, tc.source, err)
			}
		})
	}
}
