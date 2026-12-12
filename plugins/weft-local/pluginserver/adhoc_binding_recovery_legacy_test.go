//go:build darwin || linux

package pluginserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/procidentity"
)

const legacyFencedReason = "observed process identity/census uncertain; sampler_fenced=1; sampler_fenced: subscription stopped; queued results cannot mutate ownership"

// reapedProcess starts a process in its own group, records its native identity and
// reaps it, so its PID and birth are real and the process is provably gone.
func reapedProcess(t *testing.T, nonce string) execproc.ProcessIdentity {
	t.Helper()
	return rosterProcess(t, nonce, false)
}

// rosterProcess starts a process in its own group and records its native
// identity. Unless kept live, it is killed and reaped before returning, so its
// PID and birth are real and the process is provably gone.
func rosterProcess(t *testing.T, nonce string, live bool) execproc.ProcessIdentity {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	native, err := procidentity.Probe(pid)
	stop := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	if live {
		t.Cleanup(stop)
	} else {
		stop()
	}
	if err != nil || native.StartedAt.IsZero() {
		t.Fatalf("probe roster process: %v", err)
	}
	return execproc.ProcessIdentity{PID: pid, ParentPID: os.Getpid(), Group: pid, Birth: timefmt.Format(native.StartedAt.UTC()), Nonce: nonce}
}

// makeBindingLegacy rewrites a stranded binding into exactly the rows a host from
// before dispatcher identity leaves. The ad hoc storage schema is unchanged since
// that host (0ccd49900), and it never wrote the dispatcher_identity operation; it
// recorded the run's owner only on the execution drain row, as runner_pid with its
// start identity, and left that drain unknown when its sampler was fenced.
func makeBindingLegacy(t *testing.T, f *coordFixture, hostDB string) execproc.ProcessIdentity {
	t.Helper()
	return addFencedDrain(t, f, hostDB, true, false)
}

// addFencedDrain records an execution whose drain its fenced sampler left unknown,
// after its processes really exited. With legacy, the binding also loses its
// dispatcher identity, as an older host left it.
func addFencedDrain(t *testing.T, f *coordFixture, hostDB string, legacy, escaped bool) execproc.ProcessIdentity {
	t.Helper()
	db, err := sql.Open("sqlite", hostDB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	token := f.adapter.Grant.Run.Lease.Token
	var recordedPID sql.NullInt64
	var recordedBirth sql.NullString
	if err := db.QueryRow(`SELECT json_extract(CAST(payload AS TEXT),'$.value.pid'),json_extract(CAST(payload AS TEXT),'$.value.birth')
FROM adhoc_operations WHERE lease_token=? AND kind='dispatcher_identity'`, token).Scan(&recordedPID, &recordedBirth); err != nil {
		t.Fatalf("fixture dispatcher identity missing: %v", err)
	}
	// A host without native identity records the dispatcher without a PID; the
	// drain row still names a real, exited runner.
	runnerPID, runnerBirth := int(recordedPID.Int64), recordedBirth.String
	if !recordedPID.Valid || runnerPID <= 1 || runnerBirth == "" {
		runner := reapedProcess(t, uuid.NewString())
		runnerPID, runnerBirth = runner.PID, runner.Birth
	}
	if legacy {
		result, err := db.Exec(`DELETE FROM adhoc_operations WHERE lease_token=? AND kind='dispatcher_identity'`, token)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := result.RowsAffected(); n != 1 {
			t.Fatalf("deleted %d dispatcher identities", n)
		}
	}
	nonce := uuid.NewString()
	leader := rosterProcess(t, nonce, escaped)
	evidence := execproc.ProcessEvidence{Nonce: nonce, Leader: leader, Owned: []execproc.ProcessIdentity{leader}, Joined: true, Reason: legacyFencedReason}
	receipt, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	owned, err := json.Marshal(evidence.Owned)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,owned_processes,drain_receipt,updated_at)
VALUES(?,?,?,?,'unknown',?,?,?)`, nonce, token, runnerPID, runnerBirth, owned, receipt, timefmt.Format(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	return leader
}

type legacyBindingFixture struct {
	f          *coordFixture
	cfg        adhoclease.Config
	attachment *adhoclease.EffectAttachment
	call       taskcoord.Call
	claimant   string
	census     *legacyCensus
}

// The runner and roster leader have both been reaped. Model their absence
// without requiring every unrelated process on the build host to be readable.
type legacyCensus struct {
	table procidentity.IndependentTable
	err   error
	reads int
}

func (c *legacyCensus) capture(context.Context) (procidentity.IndependentTable, error) {
	c.reads++
	return c.table, c.err
}

func newLegacyBindingFixture(t *testing.T) legacyBindingFixture {
	t.Helper()
	l := newFencedBindingFixture(t, func(f *coordFixture, hostDB string) { makeBindingLegacy(t, f, hostDB) })
	l.census = &legacyCensus{table: procidentity.IndependentTable{
		OperatorUID: int64(os.Geteuid()),
		Host:        daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)},
	}}
	// Both real births are after this fixed boot, exercising the same-boot proof.
	l.attachment.SetRecoveryCensusForTest(time.Unix(1, 0).UTC(), l.census.capture)
	return l
}

func newFencedBindingFixture(t *testing.T, prepare func(*coordFixture, string)) legacyBindingFixture {
	t.Helper()
	f := newCoordFixture(t)
	call := strandRetainedBinding(t, f)
	ctx := t.Context()
	journal := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
	inputs := f.runtimeInputs(t)
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := journal.ExistingAdhocConfig(ctx, layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	prepare(f, cfg.Path)
	attachment, err := adhoclease.OpenEffectAttachment(ctx, cfg.Path, layout, cfg.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = attachment.Close() })
	task, err := f.store.GetTask(ctx, f.task)
	if err != nil || task.ClaimedBy == "" {
		t.Fatalf("fixture task is not claimed: %v", err)
	}
	return legacyBindingFixture{f: f, cfg: cfg, attachment: attachment, call: call, claimant: task.ClaimedBy}
}

func (l legacyBindingFixture) retained(t *testing.T) adhoclease.BindingRecoveryEntry {
	t.Helper()
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reader.RetainedBindings(t.Context(), l.f.root)
	if err = errors.Join(err, reader.Close()); err != nil || len(rows) != 1 {
		t.Fatalf("expected one retained binding, got %d: %v", len(rows), err)
	}
	return rows[0]
}

func nativeIdentityAvailable() bool { return runtime.GOOS != "linux" || os.Geteuid() == 0 }

// AC1: a recovery_required stored-task run whose binding an older host created
// cannot be settled, so its task cannot be released.
func TestLegacyBindingStrandsTaskWithoutAttestation(t *testing.T) {
	l := newLegacyBindingFixture(t)
	ctx := t.Context()
	row := l.retained(t)
	_, _, err := l.attachment.BeginBindingRecovery(ctx, adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: l.f.root, ExpectedRecord: row.Digest, Reason: "settle a legacy binding"})
	if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) {
		t.Fatalf("legacy binding without attestation was not held: %v", err)
	}
	if _, err := newRootTaskService(l.f.store, l.f.root).Release(ctx, l.f.task, l.claimant, "release a stranded legacy task"); err == nil {
		t.Fatal("stranded legacy task released while its binding is held")
	}
	t.Logf("native identity available=%v: legacy binding held without attestation and its task stayed unreleasable", nativeIdentityAvailable())
}

// AC2 and AC3: with the operator's attestation, a legacy binding whose recorded
// owners are all gone settles, and the task is then released and re-claimed through
// the normal task service.
func TestLegacyBindingSettlesWithAttestationThenReleasesAndReclaims(t *testing.T) {
	l := newLegacyBindingFixture(t)
	ctx := t.Context()
	row := l.retained(t)
	req := adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: l.f.root, ExpectedRecord: row.Digest, Reason: "settle a legacy binding",
		LegacyHostAttestation: "this machine and PID namespace ran the binding"}
	handle, _, err := l.attachment.BeginBindingRecovery(ctx, req)
	if !nativeIdentityAvailable() {
		if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) {
			t.Fatalf("host without native identity did not hold the legacy binding: %v", err)
		}
		t.Log("native identity unavailable on this host: the refusal branch ran")
		return
	}
	if err != nil {
		t.Fatalf("attested legacy binding was not admitted: %v", err)
	}
	open := func(context.Context, *adhoclease.BindingRecovery) (taskcoord.Call, func() error, error) {
		return l.call, func() error { return nil }, nil
	}
	result, err := taskcoord.SettleBinding(ctx, handle, open)
	if err != nil || result.State != "confirmed" || !result.GuardAbsent {
		t.Fatalf("legacy settlement state=%s: %v", result.State, err)
	}
	service := newRootTaskService(l.f.store, l.f.root)
	if _, err := service.Release(ctx, l.f.task, l.claimant, "release the claim after legacy settlement"); err != nil {
		t.Fatalf("release after settlement: %v", err)
	}
	if _, err := service.Claim(ctx, l.f.task, "re-claiming-agent"); err != nil {
		t.Fatalf("re-claim after release: %v", err)
	}
	t.Log("native identity available: legacy binding settled, then released and re-claimed")
}

func TestLegacyBindingRecoveryLivenessUnderLoad(t *testing.T) {
	l := newLegacyBindingFixture(t)
	ctx := t.Context()
	row := l.retained(t)
	req := adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: l.f.root, ExpectedRecord: row.Digest, Reason: "settle a legacy binding",
		LegacyHostAttestation: "this machine and PID namespace ran the binding"}

	// A missed inspection deadline must hold the guard even after both
	// children exited. Only a fresh, complete observation can clear it.
	l.census.err = context.DeadlineExceeded
	if _, _, err := l.attachment.BeginBindingRecovery(ctx, req); !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) || l.f.count(t, "adhoc_task_guards") != 1 {
		t.Fatalf("unavailable census did not hold the binding: %v", err)
	}
	l.census.err = nil
	if nativeIdentityAvailable() {
		var runner execproc.ProcessIdentity
		if err := l.openHostDB(t).QueryRow(`SELECT runner_pid, runner_start_identity FROM adhoc_execution_drains WHERE lease_token=?`,
			l.f.adapter.Grant.Run.Lease.Token).Scan(&runner.PID, &runner.Birth); err != nil {
			t.Fatal(err)
		}
		l.census.table.Processes = []procidentity.NativeProcess{{Process: runner, UID: int64(os.Geteuid())}}
		if _, _, err := l.attachment.BeginBindingRecovery(ctx, req); !errors.Is(err, adhoclease.ErrBindingOwnerLive) || l.f.count(t, "adhoc_task_guards") != 1 {
			t.Fatalf("live runner did not hold the binding: %v", err)
		}
		l.census.table.Processes = nil
	}
	handle, _, err := l.attachment.BeginBindingRecovery(ctx, req)
	if !nativeIdentityAvailable() {
		if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) || l.census.reads < 2 {
			t.Fatalf("expected refusal after fresh census without native identity: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	before := l.census.reads
	result, err := taskcoord.SettleBinding(ctx, handle, l.settleOpen(l.call))
	if err != nil || result.State != "confirmed" || !result.GuardAbsent || l.census.reads == before {
		t.Fatalf("settlement state=%s guardAbsent=%v census reads=%d->%d: %v", result.State, result.GuardAbsent, before, l.census.reads, err)
	}
}

// openHostDB opens the authority store the fixture's recovery reads.
func (l legacyBindingFixture) openHostDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", l.cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func (l legacyBindingFixture) settleOpen(call taskcoord.Call) func(context.Context, *adhoclease.BindingRecovery) (taskcoord.Call, func() error, error) {
	return func(context.Context, *adhoclease.BindingRecovery) (taskcoord.Call, func() error, error) {
		return call, func() error { return nil }, nil
	}
}

// AC2(d): a modern binding whose drain its fenced sampler left unknown settles once
// a complete census on the dispatcher's own host shows every owner gone.
func TestModernBindingWithFencedDrainSettles(t *testing.T) {
	l := newFencedBindingFixture(t, func(f *coordFixture, hostDB string) { addFencedDrain(t, f, hostDB, false, false) })
	ctx := t.Context()
	row := l.retained(t)
	handle, _, err := l.attachment.BeginBindingRecovery(ctx, adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: l.f.root, ExpectedRecord: row.Digest, Reason: "settle a fenced drain"})
	if !nativeIdentityAvailable() {
		if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) {
			t.Fatalf("host without native identity did not hold the binding: %v", err)
		}
		t.Log("native identity unavailable on this host: the refusal branch ran")
		return
	}
	if err != nil {
		t.Fatalf("modern binding with a fenced drain was not admitted: %v", err)
	}
	result, err := taskcoord.SettleBinding(ctx, handle, l.settleOpen(l.call))
	if err != nil || result.State != "confirmed" || !result.GuardAbsent {
		t.Fatalf("modern fenced settlement state=%s: %v", result.State, err)
	}
	var proof string
	if err := l.openHostDB(t).QueryRow(`SELECT json_extract(CAST(payload AS TEXT),'$.value.proof') FROM adhoc_operations WHERE kind='recovery_observation'`).Scan(&proof); err != nil || proof != "dispatcher_identity" {
		t.Fatalf("modern recovery observation proof=%q: %v", proof, err)
	}
	t.Log("native identity available: modern binding with a fenced drain settled under the dispatcher identity proof")
}

// AC2(d), refusal: a modern binding whose fenced drain still has a live roster
// process is held, and nothing is released.
func TestModernBindingWithEscapedProcessIsHeld(t *testing.T) {
	l := newFencedBindingFixture(t, func(f *coordFixture, hostDB string) { addFencedDrain(t, f, hostDB, false, true) })
	row := l.retained(t)
	_, _, err := l.attachment.BeginBindingRecovery(t.Context(), adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: l.f.root, ExpectedRecord: row.Digest, Reason: "settle a fenced drain"})
	if !nativeIdentityAvailable() {
		if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) {
			t.Fatalf("host without native identity did not hold the binding: %v", err)
		}
		t.Log("native identity unavailable on this host: the refusal branch ran")
		return
	}
	if !errors.Is(err, adhoclease.ErrBindingDrainUnproven) || l.f.count(t, "adhoc_task_guards") != 1 {
		t.Fatalf("a live roster process did not hold the binding: %v", err)
	}
	if _, err := newRootTaskService(l.f.store, l.f.root).Release(t.Context(), l.f.task, l.claimant, "release while a roster process lives"); err == nil {
		t.Fatal("task released while its binding is held")
	}
	t.Log("native identity available: a live roster process held the binding and the task")
}

// AC2(e): a dispatcher identity row that exists but cannot be read, is not
// confirmed or has another kind never falls back to the attested legacy proof.
func TestUnreadableDispatcherIdentityNeverFallsBack(t *testing.T) {
	for name, damage := range map[string]string{
		"undecodable": `UPDATE adhoc_operations SET payload=CAST('{"value":{"unexpected":true}}' AS BLOB) WHERE lease_token=? AND kind='dispatcher_identity'`,
		"unconfirmed": `UPDATE adhoc_operations SET state='pending' WHERE lease_token=? AND kind='dispatcher_identity'`,
		"other-kind":  `UPDATE adhoc_operations SET kind='progress' WHERE lease_token=? AND kind='dispatcher_identity'`,
	} {
		t.Run(name, func(t *testing.T) {
			l := newFencedBindingFixture(t, func(f *coordFixture, hostDB string) {
				addFencedDrain(t, f, hostDB, false, false)
				db, err := sql.Open("sqlite", hostDB)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				if _, err := db.Exec(damage, f.adapter.Grant.Run.Lease.Token); err != nil {
					t.Fatal(err)
				}
			})
			row := l.retained(t)
			_, _, err := l.attachment.BeginBindingRecovery(t.Context(), adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: l.f.root, ExpectedRecord: row.Digest, Reason: "settle a damaged binding",
				LegacyHostAttestation: "this machine and PID namespace ran the binding"})
			if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) || strings.Contains(err.Error(), "legacy owner proof") {
				t.Fatalf("damaged dispatcher identity was not held without the legacy fallback: %v", err)
			}
			t.Logf("%s dispatcher identity stayed unproven and the legacy proof never ran", name)
		})
	}
}

// AC2(f): after an uncertain audit, the identical request retries and settles. Each
// attempt's observation is its own record; the audit intent never carries one.
func TestLegacyBindingRetryAfterUncertainAudit(t *testing.T) {
	l := newLegacyBindingFixture(t)
	ctx := t.Context()
	row := l.retained(t)
	req := adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: l.f.root, ExpectedRecord: row.Digest, Reason: "settle a legacy binding",
		LegacyHostAttestation: "this machine and PID namespace ran the binding"}
	handle, _, err := l.attachment.BeginBindingRecovery(ctx, req)
	if !nativeIdentityAvailable() {
		if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) {
			t.Fatalf("host without native identity did not hold the legacy binding: %v", err)
		}
		t.Log("native identity unavailable on this host: the refusal branch ran")
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	lost, releases := false, 0
	var released, inspected []json.RawMessage
	reference := func(raw json.RawMessage) json.RawMessage {
		var params daemonproto.AdhocEffectParams
		if err := json.Unmarshal(raw, &params); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(params.Reference)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	lossy := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		switch method {
		case daemonproto.MethodTaskAdhocRelease:
			releases++
			released = append(released, reference(raw))
		case daemonproto.MethodTaskAdhocInspect:
			inspected = append(inspected, reference(raw))
		}
		resp, err := l.call(ctx, method, raw)
		if method == daemonproto.MethodTaskAdhocRelease && err == nil && !lost {
			lost = true
			return nil, errors.New("fixture lost the response after durable guard release")
		}
		return resp, err
	}
	if _, err := taskcoord.SettleBinding(ctx, handle, l.settleOpen(lossy)); !errors.Is(err, adhoclease.ErrBindingRemoteUnproven) || !lost {
		t.Fatalf("lost release response was not retained as uncertain: %v", err)
	}
	changed := req
	changed.LegacyHostAttestation = "a different statement"
	if _, _, err := l.attachment.BeginBindingRecovery(ctx, changed); !errors.Is(err, adhoclease.ErrBindingRecoveryConflict) {
		t.Fatalf("a retry with a different attestation was not a conflict: %v", err)
	}
	t.Log("a retry with a different attestation conflicts with the audit")
	handle, _, err = l.attachment.BeginBindingRecovery(ctx, req)
	if err != nil {
		t.Fatalf("identical retry after an uncertain audit was refused: %v", err)
	}
	result, err := taskcoord.SettleBinding(ctx, handle, l.settleOpen(lossy))
	if err != nil || result.State != "confirmed" {
		t.Fatalf("retry settlement state=%s: %v", result.State, err)
	}
	// The retry reads back the lost release by its original signed reference and
	// never signs a second one.
	if releases != 1 || len(released) != 1 || !slices.ContainsFunc(inspected, func(raw json.RawMessage) bool { return bytes.Equal(raw, released[0]) }) {
		t.Fatalf("retry did not inspect the original release reference: releases=%d inspected=%d", releases, len(inspected))
	}
	t.Log("the retry inspected the original release reference and sent no second release")
	db := l.openHostDB(t)
	var attempts, intentObservations int
	if err := db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE kind='recovery_observation' AND state='confirmed'
AND json_extract(CAST(payload AS TEXT),'$.value.audit_operation_id')=?`, result.Receipt.OperationID).Scan(&attempts); err != nil || attempts != 2 {
		t.Fatalf("expected one observation per attempt, got %d: %v", attempts, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE operation_id=? AND (json_extract(CAST(payload AS TEXT),'$.value.census_host') IS NOT NULL
OR json_extract(CAST(payload AS TEXT),'$.value.legacy_host_attestation')<>?)`, result.Receipt.OperationID, req.LegacyHostAttestation).Scan(&intentObservations); err != nil || intentObservations != 0 {
		t.Fatalf("audit intent carries an observation or lacks the attestation: %v", err)
	}
	t.Log("identical retry settled; two attempt observations were recorded apart from the attested intent")
}
