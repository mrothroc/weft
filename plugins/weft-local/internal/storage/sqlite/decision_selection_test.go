package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type decisionSelectionFixture struct {
	s     *SQLiteStore
	l     *SQLiteTaskLeaser
	grant *QueueLeaseRecord
	trace *RenewalSQLTrace
	clock atomic.Int64
	p     daemonproto.OutsideDecisionSelectionAuthorizeParams
	ctx   context.Context
}

func selectionFixture(t *testing.T) *decisionSelectionFixture {
	t.Helper()
	f := &decisionSelectionFixture{}
	f.s, f.trace = NewRenewalTraceStoreForTest(t, t.TempDir())
	f.l = NewSQLiteTaskLeaserWithProjectRoot(f.s.DB(), "owner", f.s.projectRoot, []string{"engine"})
	f.l.ConfigureBoundAdmissionContract(true)
	f.clock.Store(time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC).UnixNano())
	if err := f.l.ConfigureLeaseClock(time.Minute, func() time.Time { return time.Unix(0, f.clock.Load()).UTC() }); err != nil {
		t.Fatal(err)
	}
	input := runQueueInput()
	input.TaskID = sessionTask(t, f.s).ID
	input.ProjectRoot = f.s.projectRoot
	if err := f.l.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	grant, err := f.l.LeaseTaskPreparedVersion(t.Context(), f.s, 2, func(context.Context, storage.Store, *QueueLeaseRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	f.grant = grant
	raw, err := os.ReadFile("../../../../../core/plugin/daemonproto/conformancetest/testdata/outside_decision/selection_authorize_request.json")
	if err != nil {
		t.Fatal(err)
	}
	f.p, err = daemonproto.DecodeOutsideDecisionSelectionAuthorizeParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	namespace, err := f.l.DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a := f.p.Authority.Worker
	a.Run = grant.Run
	a.Lease = grant.Run.Lease
	a.LeaseToken = grant.LeaseToken
	a.Source.Admission = daemonproto.OutsideDecisionAdmissionIdentity{ProviderNamespace: namespace, RepoRoot: f.s.projectRoot, ProviderAdmissionKey: grant.Run.ProviderAdmissionKey, RunID: grant.Run.RunID}
	a.Source.EntityRef = grant.TaskID
	a.Source.Attempt = grant.Run.Attempt
	a.Source.LeaseGeneration = grant.LeaseGeneration
	a.Source.LeaseReferenceDigest, err = daemonproto.OutsideDecisionLeaseDigest(namespace, a.Lease)
	if err != nil {
		t.Fatal(err)
	}
	f.p.ExpectedProviderNamespace = namespace
	e := &f.p.Event
	e.RunID = grant.Run.RunID
	e.Attempt = grant.Run.Attempt
	e.LeaseGeneration = grant.LeaseGeneration
	selected, err := executor.DecodeOutsideDecisionSelected(e.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected.ProviderNamespace = namespace
	selected.EntityRef = grant.TaskID
	selected.SourceBinding, err = json.Marshal(daemonproto.OutsideDecisionSourceFromWorker(a.Source))
	if err != nil {
		t.Fatal(err)
	}
	e.Payload, err = json.Marshal(selected)
	if err != nil {
		t.Fatal(err)
	}
	f.p.EventDigest, err = daemonproto.OutsideDecisionEventDigest(*e)
	if err != nil {
		t.Fatal(err)
	}
	f.ctx = executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: grant.Run, Lease: grant.Run.Lease, ExecutionID: a.ExecutionID, TaskID: grant.TaskID})
	f.trace.Reset(nil)
	return f
}

type historyReader struct {
	err   error
	calls int
}

func (r *historyReader) AuthorizeDecisionHistory(context.Context, daemonproto.OutsideDecisionSource) error {
	r.calls++
	return r.err
}
func selectionRead(p daemonproto.OutsideDecisionSelectionAuthorizeParams, r daemonproto.OutsideDecisionSelectionReceipt) daemonproto.OutsideDecisionSelectionReadParams {
	return daemonproto.OutsideDecisionSelectionReadParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: r.Source, ReceiptID: r.ReceiptID}, OutcomeID: p.OutcomeID, EventID: p.Event.EventID, EventDigest: p.EventDigest}
}
func TestDecisionSelectionNativeReceipts(t *testing.T) {
	f := selectionFixture(t)
	first, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p)
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Add(int64(time.Second))
	again, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatal("exact replay changed receipt", err)
	}
	var rawBefore []byte
	if err = f.s.DB().QueryRow(`SELECT receipt FROM decision_selection_authorizations`).Scan(&rawBefore); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*daemonproto.OutsideDecisionSelectionAuthorizeParams){func(p *daemonproto.OutsideDecisionSelectionAuthorizeParams) { p.Event.Sequence++ }, func(p *daemonproto.OutsideDecisionSelectionAuthorizeParams) { p.Event.EventID = "changed-event" }} {
		changed := f.p
		mutate(&changed)
		changed.EventDigest, err = daemonproto.OutsideDecisionEventDigest(changed.Event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.l.AuthorizeDecisionSelection(f.ctx, f.s, changed); err == nil {
			t.Fatal("conflicting terminal slot accepted")
		}
	}
	// No bearer material or mutable decision is recorded by authorization.
	if strings.Contains(string(rawBefore), f.grant.LeaseToken) {
		t.Fatal("lease bearer leaked into receipt")
	}
	var count int
	if err = f.s.DB().QueryRow(`SELECT count(*) FROM task_decisions`).Scan(&count); err != nil || count != 0 {
		t.Fatal("selection published decision", err)
	}
	if err = f.l.DeclineLease(f.ctx, f.grant.Run.Lease); err != nil {
		t.Fatal(err)
	}
	if _, err = f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("revoked holder allocated/replayed as live authority", err)
	}
	reader := &historyReader{}
	out, err := f.s.ReadDecisionSelection(t.Context(), selectionRead(f.p, first.Receipt), reader)
	if err != nil || !out.Found || !reflect.DeepEqual(out.Receipts[0], first.Receipt) || reader.calls != 1 {
		t.Fatal("historical exact read failed", err)
	}
	denied := &historyReader{err: errors.New("principal refused")}
	f.trace.Reset(nil)
	if _, err = f.s.ReadDecisionSelection(t.Context(), selectionRead(f.p, first.Receipt), denied); !errors.Is(err, denied.err) || len(f.trace.Statements()) != 0 {
		t.Fatal("read occurred before independent authorization", err)
	}
	if _, err = f.s.ReadDecisionSelection(t.Context(), selectionRead(f.p, first.Receipt), nil); err == nil {
		t.Fatal("receipt ID accepted as credential")
	}
	if _, err = f.s.DB().Exec(`DELETE FROM task_queue WHERE id=?`, f.grant.RowID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.DB().Exec(`DELETE FROM tasks WHERE id=?`, f.grant.TaskID); err != nil {
		t.Fatal(err)
	}
	path, root := f.s.dbPath, f.s.projectRoot
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	out, err = reopened.ReadDecisionSelection(t.Context(), selectionRead(f.p, first.Receipt), reader)
	if err != nil || !out.Found || !reflect.DeepEqual(out.Receipts[0], first.Receipt) {
		t.Fatal("receipt lost after deletion/restart", err)
	}
	var rawAfter []byte
	if err = reopened.DB().QueryRow(`SELECT receipt FROM decision_selection_authorizations`).Scan(&rawAfter); err != nil || string(rawAfter) != string(rawBefore) {
		t.Fatal("receipt bytes rebuilt", err)
	}
}

func TestDecisionSelectionMissingKeyBeforeEffects(t *testing.T) {
	f := selectionFixture(t)
	binding, _ := executor.LeaseBindingFromContext(f.ctx)
	binding.Run.ProviderAdmissionKey = ""
	f.trace.Reset(nil)
	_, err := f.l.AuthorizeDecisionSelection(executor.WithLeaseBinding(t.Context(), binding), f.s, f.p)
	var missing *executor.MissingProviderAdmissionKeyError
	if !errors.As(err, &missing) || len(f.trace.Statements()) != 0 {
		t.Fatal("missing key did not refuse before SQL", err)
	}
}
func TestDecisionSelectionRollback(t *testing.T) {
	f := selectionFixture(t)
	if _, err := f.s.DB().Exec(`CREATE TRIGGER refuse_selection BEFORE INSERT ON decision_selection_authorizations BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); err == nil {
		t.Fatal("failed insert acknowledged")
	}
	for _, table := range []string{"decision_run_authorizations", "decision_selection_authorizations"} {
		var count int
		if err := f.s.DB().QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("partial authorization commit", table, err)
		}
	}
}

func TestDecisionSelectionHistoricalReadRejectsChangedEvidence(t *testing.T) {
	f := selectionFixture(t)
	first, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*daemonproto.OutsideDecisionSelectionReadParams){
		func(p *daemonproto.OutsideDecisionSelectionReadParams) { p.Reader.ReceiptID = "forged-receipt" },
		func(p *daemonproto.OutsideDecisionSelectionReadParams) { p.EventID = "other-event" },
		func(p *daemonproto.OutsideDecisionSelectionReadParams) { p.EventDigest = strings.Repeat("b", 64) },
		func(p *daemonproto.OutsideDecisionSelectionReadParams) { p.Reader.Source.Attempt++ },
	} {
		p := selectionRead(f.p, first.Receipt)
		mutate(&p)
		if _, err = f.s.ReadDecisionSelection(t.Context(), p, &historyReader{}); err == nil {
			t.Fatal("historical read authenticated changed evidence")
		}
	}
}

func TestDecisionSelectionLostReplyHistoricalRecovery(t *testing.T) {
	f := selectionFixture(t)
	committed, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p)
	if err != nil {
		t.Fatal(err)
	}
	// The caller retained the frozen candidate but lost the authorization reply,
	// so it has no receipt ID. The independent principal still must authorize it.
	request := selectionRead(f.p, committed.Receipt)
	request.Reader.ReceiptID = ""
	if err = f.l.DeclineLease(f.ctx, f.grant.Run.Lease); err != nil {
		t.Fatal(err)
	}
	result, err := f.s.ReadDecisionSelection(t.Context(), request, &historyReader{})
	if err != nil || !result.Found || !reflect.DeepEqual(result.Receipts[0], committed.Receipt) {
		t.Fatal("lost reply cannot recover original historical authorization", err)
	}
}
