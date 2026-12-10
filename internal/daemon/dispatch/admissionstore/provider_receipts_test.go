package admissionstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

func effectReceipt(p daemonproto.DispatchLifecycleApplyParams) daemonproto.DispatchLifecycleReceipt {
	r := daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: p.Binding, EffectID: p.EffectID, Kind: p.Command.Kind, CommandDigest: p.CommandDigest, AppliedGeneration: p.Handle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC()}
	if r.Kind == "abandon" {
		r.SessionClosure = &daemonproto.DispatchSessionClosure{SessionID: r.Binding.SessionID, PreparationID: r.Binding.PreparationID, RunID: r.Binding.RunID, PreviousStatus: "active", Status: "abandoned"}
	}
	return r
}

func TestProviderReceiptReconcilesEveryCompensationEffect(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(map[bool]string{false: "reopen_absent", true: "reopen_applied"}[applied], func(t *testing.T) {
			s, r, _, _, epoch := acceptedResolutionFixture(t)
			p := receiptPort(t, s)
			// This fixture supplies a redispatch binding. Reset its synthetic local
			// acceptance so the compensation state machine starts unexposed.
			if err := s.immediate(t.Context(), func(c *sql.Conn) error {
				v, e := loadSubmission(t.Context(), c, r)
				if e != nil {
					return e
				}
				v.Outcome = ""
				return saveSubmission(t.Context(), c, r, v)
			}); err != nil {
				t.Fatal(err)
			}
			reason, actor := "retry", "daemon:redispatch"
			command := daemonproto.DispatchLifecycleCommand{Kind: "reopen", Reason: &reason, Actor: &actor}
			reopen, err := p.GrantProviderEffect(t.Context(), r, epoch, command)
			if err != nil {
				t.Fatal(err)
			}
			var receipts []daemonproto.DispatchLifecycleReceipt
			if applied {
				receipts = append(receipts, effectReceipt(reopen))
			}
			// Effect happened (or never reached the provider), then the host crashed
			// before recording any acknowledgement. A fresh fence settles history.
			epoch = receiptEpoch(t, New(s.path), r)
			if applied {
				if _, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "open", receipts...)); err != nil {
					t.Fatal(err)
				}
			}
			if sealed, err := p.SealGuardedUnused(t.Context(), r, epoch); err != nil || !sealed {
				t.Fatal("unexposed candidate did not seal", err)
			}
			seal, err := p.GrantProviderEffect(t.Context(), r, epoch, daemonproto.DispatchLifecycleCommand{Kind: "seal_rejected"})
			if err != nil {
				t.Fatal(err)
			}
			receipts = append(receipts, effectReceipt(seal))
			sort.Slice(receipts, func(i, j int) bool { return receipts[i].Kind < receipts[j].Kind })
			v, err := p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "rejecting", receipts...))
			if err != nil {
				t.Fatal(err)
			}
			if !applied && (v.Effects["reopen"].State != "not_applied" || v.Effects["reopen"].Origin != "provider_absence") {
				t.Fatal("sealed absence fabricated a reopen acknowledgement")
			}
			if applied {
				restore, err := p.GrantProviderEffect(t.Context(), r, epoch, daemonproto.DispatchLifecycleCommand{Kind: "restore", Reason: &reason, Actor: &actor})
				if err != nil {
					t.Fatal(err)
				}
				receipts = append(receipts, effectReceipt(restore))
				sort.Slice(receipts, func(i, j int) bool { return receipts[i].Kind < receipts[j].Kind })
				epoch = receiptEpoch(t, s, r)
				if _, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "rejecting", receipts...)); err != nil {
					t.Fatal("lost restore ack did not reconcile", err)
				}
			}
			abandon, err := p.GrantProviderEffect(t.Context(), r, epoch, daemonproto.DispatchLifecycleCommand{Kind: "abandon"})
			if err != nil {
				t.Fatal(err)
			}
			receipts = append(receipts, effectReceipt(abandon))
			sort.Slice(receipts, func(i, j int) bool { return receipts[i].Kind < receipts[j].Kind })
			epoch = receiptEpoch(t, s, r)
			v, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "rejected", receipts...))
			if err != nil || !v.Compensated() {
				t.Fatal("terminal abandon receipt did not settle compensation", err)
			}
		})
	}
}

type receiptJournal interface {
	GrantProviderEffect(context.Context, Record, daemonproto.DispatchLifecycleReadParams, daemonproto.DispatchLifecycleCommand) (daemonproto.DispatchLifecycleApplyParams, error)
	SettleProviderSnapshot(context.Context, Record, daemonproto.DispatchLifecycleReadParams, json.RawMessage) (Submission, error)
	BeginGuardedSubmission(context.Context, Record, daemonproto.DispatchLifecycleReadParams, string, string, time.Time, func(executor.RunAdmission) ([]byte, error)) (Invocation, hostproto.EnqueueParams, error)
	FinishGuardedSubmission(context.Context, Record, daemonproto.DispatchLifecycleReadParams, string, string) (Submission, error)
	SealGuardedUnused(context.Context, Record, daemonproto.DispatchLifecycleReadParams) (bool, error)
}

func receiptPort(t *testing.T, s *Store) receiptJournal {
	t.Helper()
	p, ok := any(s).(receiptJournal)
	if !ok {
		t.Fatal("missing receipt-aware host journal")
	}
	return p
}
func receiptEpoch(t *testing.T, s *Store, r Record) daemonproto.DispatchLifecycleReadParams {
	t.Helper()
	open, err := s.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := s.RecordProviderHandle(t.Context(), r, open, epochResponse(t, open))
	if err != nil {
		t.Fatal(err)
	}
	return epoch
}
func guardedJournalBuild(t *testing.T, r Record, epoch daemonproto.DispatchLifecycleReadParams) func(executor.RunAdmission) ([]byte, error) {
	t.Helper()
	return func(run executor.RunAdmission) ([]byte, error) {
		return json.Marshal(map[string]any{"admission_key": r.ProviderAdmissionKey, "run_admission": run, "task_id": epoch.Binding.TaskID, "task_spec": []byte(`{}`), "required_engine": "engine", "labels": map[string]string{"project_root": epoch.Binding.RepoRoot}, "contract": map[string]any{"execution_timeout": "30m"}})
	}
}
func snapshotBytes(t *testing.T, epoch daemonproto.DispatchLifecycleReadParams, phase string, receipts ...daemonproto.DispatchLifecycleReceipt) json.RawMessage {
	t.Helper()
	if receipts == nil {
		receipts = []daemonproto.DispatchLifecycleReceipt{}
	}
	raw, err := json.Marshal(daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: epoch.Binding, Handle: epoch.Handle, ProviderNamespace: epoch.ExpectedProviderNamespace, Phase: phase, Receipts: receipts})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func acceptanceReceipt(t *testing.T, p hostproto.EnqueueParams) daemonproto.DispatchLifecycleReceipt {
	t.Helper()
	facts, err := hostproto.DecodeEnqueueAdmissionFacts(p.Request)
	if err != nil {
		t.Fatal(err)
	}
	command, err := daemonproto.DispatchAcceptanceDigest(*p.LifecycleBinding, p.RequestDigest)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: *p.LifecycleBinding, EffectID: p.AcceptanceEffectID, Kind: "acceptance", CommandDigest: command, AppliedGeneration: p.LifecycleHandle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC(), RequestDigest: p.RequestDigest, RunAdmission: &facts.Run}
}

func TestProviderReceiptAcceptanceSettlesWithoutChangingInvocationHistory(t *testing.T) {
	s, r := publishedPreparation(t)
	p := receiptPort(t, s)
	epoch := receiptEpoch(t, s, r)
	a, envelope, err := p.BeginGuardedSubmission(t.Context(), r, epoch, DedupContract, "provider-ns", time.Now(), guardedJournalBuild(t, r, epoch))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hostproto.DecodeGuardedEnqueueParams(raw); err != nil {
		t.Fatal("guard was not durably frozen", err)
	}
	if _, err = p.FinishGuardedSubmission(t.Context(), r, epoch, a.Token, "unknown"); err != nil {
		t.Fatal(err)
	}
	receipt := acceptanceReceipt(t, envelope)
	// The same candidate is reopened under a new epoch after the lost ack.
	epoch = receiptEpoch(t, New(s.path), r)
	v, err := p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "accepted", receipt))
	if err != nil || v.Outcome != "accepted" {
		t.Fatal("acceptance did not settle aggregate", err)
	}
	if _, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "accepted", receipt)); err != nil {
		t.Fatal("exact receipt replay failed", err)
	}
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var outcome string
	var evidence, attempts int
	if err = db.QueryRow("SELECT outcome FROM dispatch_enqueue_attempts WHERE token=?", a.Token).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT count(*) FROM dispatch_provider_evidence").Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT count(*) FROM dispatch_enqueue_attempts").Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if outcome != "unknown" || evidence != 1 || attempts != 1 {
		t.Fatal("receipt reconciliation rewrote history or added another invocation")
	}
}

func TestProviderReceiptFreezesGuardAndFencesUnknownSettlement(t *testing.T) {
	s, r := publishedPreparation(t)
	p := receiptPort(t, s)
	first := receiptEpoch(t, s, r)
	a, one, err := p.BeginGuardedSubmission(t.Context(), r, first, DedupContract, "provider-ns", time.Now(), guardedJournalBuild(t, r, first))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.FinishGuardedSubmission(t.Context(), r, first, a.Token, "accepted"); err == nil {
		t.Fatal("bare success fabricated acceptance evidence")
	}
	second := receiptEpoch(t, s, r)
	if _, err = p.FinishGuardedSubmission(t.Context(), r, first, a.Token, "rejected"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale outcome settled under a newer epoch", err)
	}
	b, two, err := p.BeginGuardedSubmission(t.Context(), r, second, DedupContract, "provider-ns", time.Now().Add(time.Hour), func(executor.RunAdmission) ([]byte, error) { t.Error("rebuilt frozen request"); return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	if one.AcceptanceEffectID != two.AcceptanceEffectID || one.RequestDigest != two.RequestDigest || string(one.Request) != string(two.Request) || one.SessionOwnershipToken != two.SessionOwnershipToken {
		t.Fatal("retry changed frozen acceptance identity")
	}
	if !a.Run.DispatchedAt.Equal(b.Run.DispatchedAt) {
		t.Fatal("retry changed journal dispatch time despite frozen request")
	}
	if _, _, err = p.BeginGuardedSubmission(t.Context(), r, second, DedupContract, "other-ns", time.Now(), nil); !errors.Is(err, dispatcherrors.ErrNamespace) {
		t.Fatal("changed namespace granted exposure", err)
	}
	if _, _, err = p.BeginGuardedSubmission(t.Context(), r, second, "", "", time.Now(), nil); !errors.Is(err, ErrDedupRequired) {
		t.Fatal("unattested retry granted exposure", err)
	}
}

func TestProviderReceiptAbsenceNeverRejectsUnknownAcceptance(t *testing.T) {
	s, r := publishedPreparation(t)
	p := receiptPort(t, s)
	epoch := receiptEpoch(t, s, r)
	a, _, err := p.BeginGuardedSubmission(t.Context(), r, epoch, DedupContract, "provider-ns", time.Now(), guardedJournalBuild(t, r, epoch))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.FinishGuardedSubmission(t.Context(), r, epoch, a.Token, "unknown"); err != nil {
		t.Fatal(err)
	}
	v, err := p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "open"))
	if err != nil {
		t.Fatal(err)
	}
	if v.Outcome != "unknown" || v.Sealed {
		t.Fatal("absence guessed rejection")
	}
	if sealed, err := p.SealGuardedUnused(t.Context(), r, epoch); err != nil || sealed {
		t.Fatal("unknown invocation was sealed", err)
	}
}

func TestProviderReceiptRejectsForgedAndChangedEvidence(t *testing.T) {
	s, r := publishedPreparation(t)
	p := receiptPort(t, s)
	epoch := receiptEpoch(t, s, r)
	_, envelope, err := p.BeginGuardedSubmission(t.Context(), r, epoch, DedupContract, "provider-ns", time.Now(), guardedJournalBuild(t, r, epoch))
	if err != nil {
		t.Fatal(err)
	}
	good := acceptanceReceipt(t, envelope)
	for _, mode := range []string{"effect", "request", "binding", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			bad := good
			switch mode {
			case "effect":
				bad.EffectID = "foreign"
			case "request":
				bad.RequestDigest = digest([]byte("wrong"))
			case "binding":
				bad.Binding.TaskID = "foreign-task"
			}
			raw := snapshotBytes(t, epoch, "accepted", bad)
			if mode == "duplicate" {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				raw = append(raw[:len(raw)-1], []byte(`,"version":1}`)...)
			}
			if _, err := p.SettleProviderSnapshot(t.Context(), r, epoch, raw); err == nil {
				t.Fatal("unverified receipt settled")
			}
		})
	}
	if _, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "accepted", good)); err != nil {
		t.Fatal(err)
	}
	changed := good
	changed.AcknowledgedAt = changed.AcknowledgedAt.Add(time.Second)
	if _, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "accepted", changed)); err == nil {
		t.Fatal("immutable receipt was overwritten")
	}
}

func TestProviderReceiptRecoveryPlanIncludesFenceAndEvidence(t *testing.T) {
	s, r := publishedPreparation(t)
	p := receiptPort(t, s)
	receiptEpoch(t, s, r)
	selector := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	before, err := s.InspectRecovery(t.Context(), selector, "operator")
	if err != nil {
		t.Fatal(err)
	}
	epoch := receiptEpoch(t, s, r)
	after, err := s.InspectRecovery(t.Context(), selector, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if before.Plan == after.Plan {
		t.Fatal("provider fence change absent from operator plan")
	}
	_, envelope, err := p.BeginGuardedSubmission(t.Context(), r, epoch, DedupContract, "provider-ns", time.Now(), guardedJournalBuild(t, r, epoch))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "accepted", acceptanceReceipt(t, envelope))); err != nil {
		t.Fatal(err)
	}
	view, err := s.InspectRecovery(t.Context(), selector, "operator")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	var evidence []json.RawMessage
	if err = json.Unmarshal(fields["provider_evidence"], &evidence); err != nil || len(evidence) != 1 {
		t.Fatal("operator inspection omitted immutable evidence", err)
	}
	if bytes.Contains(raw, []byte(envelope.SessionOwnershipToken)) || bytes.Contains(raw, []byte(epoch.Handle.Token)) {
		t.Fatal("operator inspection exposed private authority")
	}
}

func TestProviderReceiptUncertainSealHasOperatorRecoveryPlan(t *testing.T) {
	s, r := publishedPreparation(t)
	p := receiptPort(t, s)
	epoch := receiptEpoch(t, s, r)
	if sealed, err := p.SealGuardedUnused(t.Context(), r, epoch); err != nil || !sealed {
		t.Fatal(err)
	}
	if _, err := p.GrantProviderEffect(t.Context(), r, epoch, daemonproto.DispatchLifecycleCommand{Kind: "seal_rejected"}); err != nil {
		t.Fatal(err)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	view, err := s.InspectRecovery(t.Context(), sel, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if view.Submission.Namespace != epoch.ExpectedProviderNamespace {
		t.Fatal("pre-invocation operator plan lost provider namespace")
	}
	begun, err := s.BeginRecovery(t.Context(), sel, "operator", view.Plan)
	if err != nil || begun.Submission.RecoveryID == "" {
		t.Fatal("uncertain seal lacked operator recovery", err)
	}
}

func TestProviderReceiptGenerationAloneFencesAcceptance(t *testing.T) {
	s, r := publishedPreparation(t)
	p := receiptPort(t, s)
	epoch := receiptEpoch(t, s, r)
	_, envelope, err := p.BeginGuardedSubmission(t.Context(), r, epoch, DedupContract, "provider-ns", time.Now(), guardedJournalBuild(t, r, epoch))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		_, e := c.ExecContext(t.Context(), "UPDATE dispatch_provider_handles SET generation=generation+1")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "accepted", acceptanceReceipt(t, envelope))); !errors.Is(err, ErrConflict) {
		t.Fatal("generation-only fence admitted stale acceptance evidence", err)
	}
}

func TestProviderReceiptLegacyIdentityMutatorsRefuseAttachedCandidate(t *testing.T) {
	for _, operation := range []string{"stamp", "delete"} {
		t.Run(operation, func(t *testing.T) {
			s, r := publishedPreparation(t)
			var err error
			if operation == "stamp" {
				_, err = s.Stamp(t.Context(), r, time.Now())
			} else {
				_, err = s.DeleteIfRunMatches(t.Context(), r)
			}
			if !errors.Is(err, ErrRecovery) {
				t.Fatal("legacy identity mutation bypassed guarded journal", err)
			}
			c := candidate()
			c.Digest = digest([]byte("prepared-input"))
			got, err := s.Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest)
			if err != nil || got.Run.RunID != r.Run.RunID || !got.Run.DispatchedAt.IsZero() {
				t.Fatal("legacy identity mutation altered guarded candidate", err)
			}
		})
	}
}
