package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// PublishDecision is an inactive owner composition. The callback must use the
// transaction's typed task service; it cannot open another store transaction.
func (l *SQLiteTaskLeaser) PublishDecision(ctx context.Context, store storage.Store, p daemonproto.OutsideDecisionPublishParams, pause func(context.Context, storage.Store, executor.EscalationEvent) error) (out daemonproto.OutsideDecisionPublishResult, err error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok {
		return out, executor.ErrInvalidRunBinding
	}
	if err = executor.RequireProviderAdmissionKey(binding.Run); err != nil {
		return out, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeOutsideDecisionPublishParams(raw)
	if err != nil {
		return out, err
	}
	a := p.Authority.Worker
	if a == nil || !a.Run.Equal(binding.Run) || a.ExecutionID != binding.ExecutionID || a.Source.EntityRef != binding.TaskID || a.Lease != binding.Lease || a.Source.Admission.RepoRoot != l.projectRoot || pause == nil {
		return out, decisionConflict()
	}
	source := daemonproto.OutsideDecisionSourceFromWorker(a.Source)
	apply := func(terminal bool) error {
		return l.WithLeaseMutation(ctx, store, terminal, func(ctx context.Context, store storage.Store) error {
			t := store.(*txStore)
			namespace, e := queueDedupNamespace(ctx, t.tx)
			if e != nil {
				return e
			}
			if namespace != p.ExpectedProviderNamespace {
				return ErrDedupNamespaceMismatch
			}
			var body []byte
			e = t.tx.QueryRowContext(ctx, `SELECT receipt FROM decision_selection_authorizations WHERE provider_namespace=? AND repo_root=? AND admission_key=? AND run_id=? AND attempt=?`, namespace, l.projectRoot, binding.Run.ProviderAdmissionKey, binding.Run.RunID, strconv.FormatUint(binding.Run.Attempt, 10)).Scan(&body)
			if e != nil {
				return e
			}
			selected, e := daemonproto.DecodeOutsideDecisionSelectionReceipt(body)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(selected.Source, source) || selected.OutcomeID != p.OutcomeID || selected.EventID != p.SelectedEventID || selected.PublicationDigest != p.RequestDigest {
				return decisionConflict()
			}
			r, e := publishDecision(ctx, t, p, source, l.mutationNow(ctx), pause, !terminal)
			if e == nil {
				out = daemonproto.OutsideDecisionPublishResult{Version: 1, ProviderNamespace: namespace, Receipt: r}
			}
			return e
		})
	}
	err = apply(false)
	if errors.Is(err, executor.ErrLeaseLost) {
		err = apply(true)
	}
	if err != nil {
		return daemonproto.OutsideDecisionPublishResult{}, err
	}
	return out, nil
}

// PublishSignedDecision joins the authenticated signed-effect transaction. Its
// caller owns signature, first-use, incarnation and acquisition-guard validation.
// It is not a root service and grants no independent effect authority.
func PublishSignedDecision(ctx context.Context, store storage.Store, p daemonproto.OutsideDecisionPublishParams, at time.Time, pause func(context.Context, storage.Store, executor.EscalationEvent) error) (daemonproto.OutsideDecisionPublicationReceipt, error) {
	t, ok := store.(*txStore)
	if !ok || p.Authority.Kind != "adhoc" {
		return daemonproto.OutsideDecisionPublicationReceipt{}, decisionConflict()
	}
	source, err := daemonproto.OutsideDecisionAuthoritySource(p.Authority)
	if err != nil {
		return daemonproto.OutsideDecisionPublicationReceipt{}, err
	}
	return publishDecision(ctx, t, p, source, at, pause, true)
}
func publishDecision(ctx context.Context, t *txStore, p daemonproto.OutsideDecisionPublishParams, source daemonproto.OutsideDecisionSource, at time.Time, pause func(context.Context, storage.Store, executor.EscalationEvent) error, allowNew bool) (out daemonproto.OutsideDecisionPublicationReceipt, err error) {
	namespace, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return out, err
	}
	if namespace != p.ExpectedProviderNamespace {
		return out, ErrDedupNamespaceMismatch
	}
	digest, err := daemonproto.OutsideDecisionSourceDigest(source)
	if err != nil {
		return out, err
	}
	out, err = t.ReadDecisionPublication(ctx, namespace, p.OutcomeID)
	if err == nil {
		if out.RequestDigest != p.RequestDigest || out.SelectedEventID != p.SelectedEventID || out.SourceBindingDigest != digest || out.EntityRef != source.Entity() {
			return out, decisionConflict()
		}
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if !allowNew {
		return out, decisionConflict()
	}
	var event executor.EscalationEvent
	if err = jsonstrict.Decode(p.Payload, &event); err != nil {
		return out, err
	}
	if event.TaskID != source.Entity() || event.TaskID == "" {
		return out, decisionConflict()
	}
	event.Question, event.Options = scheduler.EscalationQuestionOptions(event)
	if event.Metadata == nil {
		event.Metadata = map[string]string{}
	}
	err = t.withPublicationClaim(ctx, source, func() error {
		if err = pause(ctx, t, event); err != nil {
			return err
		}
		d := daemonproto.OutsideDecisionView{ID: uuid.NewString(), EntityRef: event.TaskID, Revision: uuid.NewString(), OutcomeID: p.OutcomeID, Origin: "run", Question: event.Question, Options: event.Options, Metadata: event.Metadata, CreatedAt: at, WorktreePath: event.Metadata["worktree_path"], ExecutorName: event.Metadata["executor_name"], ContextSummary: event.Metadata["context_summary"], ConsumptionState: "unclaimed"}
		record := storage.DecisionRecord{ProviderNamespace: namespace, RepoRoot: t.projectRoot, Decision: d, Source: &source}
		if err = t.CreateTaskDecision(ctx, record); err != nil {
			return err
		}
		out = daemonproto.OutsideDecisionPublicationReceipt{Version: 1, ReceiptID: uuid.NewString(), ProviderNamespace: namespace, OutcomeID: p.OutcomeID, SelectedEventID: p.SelectedEventID, EntityRef: event.TaskID, DecisionID: d.ID, DecisionRevision: d.Revision, RequestDigest: p.RequestDigest, AcknowledgedAt: at, SourceBindingDigest: digest}
		return t.PutDecisionPublication(ctx, out)
	})
	return out, err
}
func (s *SQLiteStore) ReadDecisionPublication(ctx context.Context, p daemonproto.OutsideDecisionPublicationReadParams, auth storage.DecisionHistoryAuthorizer) (out daemonproto.OutsideDecisionPublicationReadResult, err error) {
	if auth == nil {
		return out, decisionConflict()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeOutsideDecisionPublicationReadParams(raw)
	if err != nil {
		return out, err
	}
	if err = auth.AuthorizeDecisionHistory(ctx, p.Reader.Source); err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		namespace, e := queueDedupNamespace(ctx, t.tx)
		if e != nil {
			return e
		}
		if namespace != p.ExpectedProviderNamespace {
			return ErrDedupNamespaceMismatch
		}
		source := p.Reader.Source
		if source.Admission != nil && source.Admission.RepoRoot != t.projectRoot {
			return decisionConflict()
		}
		out = daemonproto.OutsideDecisionPublicationReadResult{Version: 1, ProviderNamespace: namespace, Receipts: []daemonproto.OutsideDecisionPublicationReceipt{}}
		r, e := t.ReadDecisionPublication(ctx, namespace, p.OutcomeID)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		digest, e := daemonproto.OutsideDecisionSourceDigest(source)
		if e != nil {
			return e
		}
		if r.RequestDigest != p.RequestDigest || r.SourceBindingDigest != digest || r.EntityRef != source.Entity() || (p.Reader.ReceiptID != "" && p.Reader.ReceiptID != r.ReceiptID) {
			return decisionConflict()
		}
		out.Found = true
		out.Receipts = append(out.Receipts, r)
		return nil
	})
	return out, err
}

// withPublicationClaim derives a permit only from the acquired execution and
// its exact retained acceptance. Historical reads cannot enter this seam.
func (t *txStore) withPublicationClaim(ctx context.Context, source daemonproto.OutsideDecisionSource, fn func() error) error {
	var preparation string
	err := t.tx.QueryRowContext(ctx, `SELECT preparation_id FROM decision_consumption_claims WHERE task_id=? AND state IN ('reserved','bound','accepted')`, source.Entity()).Scan(&preparation)
	if errors.Is(err, sql.ErrNoRows) {
		return fn()
	}
	if err != nil {
		return err
	}
	claim, err := readDecisionClaim(ctx, t, preparation)
	if err != nil {
		return err
	}
	if claim.state != "accepted" || claim.namespace != source.Namespace() || claim.root != t.projectRoot {
		return decisionConflict()
	}
	var binding daemonproto.DispatchLifecycleBinding
	if err = jsonstrict.Decode(claim.binding, &binding); err != nil {
		return err
	}
	if !daemonproto.ValidLifecycleBinding(binding) {
		return decisionConflict()
	}
	run, _, _ := source.RunIdentity()
	if binding.RunID != run || binding.RepoRoot != t.projectRoot {
		return decisionConflict()
	}
	if source.Admission != nil && binding.ProviderAdmissionKey != source.Admission.ProviderAdmissionKey {
		return decisionConflict()
	}
	head, err := readDispatchHead(ctx, t.tx, binding)
	if err != nil {
		return err
	}
	if head.binding != binding || head.namespace != source.Namespace() {
		return decisionConflict()
	}
	if _, err = t.settlementAcceptance(ctx, head, claim); err != nil {
		return err
	}
	return t.withDecisionPermit(ctx, claim, fn)
}
