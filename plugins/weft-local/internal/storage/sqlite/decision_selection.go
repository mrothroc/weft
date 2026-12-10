package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.DecisionSelectionWriter = (*SQLiteTaskLeaser)(nil)
var _ storage.DecisionSelectionReader = (*SQLiteStore)(nil)

// AuthorizeDecisionSelection is deliberately not registered as a daemon handler.
// Its context comes from trusted capture; caller DTOs cannot establish authority.
func (l *SQLiteTaskLeaser) AuthorizeDecisionSelection(ctx context.Context, store storage.Store, p daemonproto.OutsideDecisionSelectionAuthorizeParams) (out daemonproto.OutsideDecisionSelectionAuthorizeResult, err error) {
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
	p, err = daemonproto.DecodeOutsideDecisionSelectionAuthorizeParams(raw)
	if err != nil {
		return out, err
	}
	a := p.Authority.Worker
	if a == nil || !a.Run.Equal(binding.Run) || a.ExecutionID != binding.ExecutionID || a.Source.EntityRef != binding.TaskID || a.Lease != binding.Lease || a.Source.Admission.RepoRoot != l.projectRoot {
		return out, decisionConflict()
	}
	err = l.WithLeaseMutation(ctx, store, false, func(ctx context.Context, scoped storage.Store) error {
		tx := scoped.(*txStore).tx
		namespace, err := queueDedupNamespace(ctx, tx)
		if err != nil {
			return err
		}
		if namespace != p.ExpectedProviderNamespace {
			return ErrDedupNamespaceMismatch
		}
		source := daemonproto.OutsideDecisionSourceFromWorker(a.Source)
		key := source.Admission
		var previous []byte
		err = tx.QueryRowContext(ctx, `SELECT receipt FROM decision_selection_authorizations WHERE provider_namespace=? AND repo_root=? AND admission_key=? AND run_id=? AND attempt=?`, namespace, key.RepoRoot, binding.Run.ProviderAdmissionKey, binding.Run.RunID, strconv.FormatUint(binding.Run.Attempt, 10)).Scan(&previous)
		if err == nil {
			receipt, e := daemonproto.DecodeOutsideDecisionSelectionReceipt(previous)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(source, receipt.Source) || receipt.OutcomeID != p.OutcomeID || receipt.EventID != p.Event.EventID || receipt.Sequence != p.Event.Sequence || receipt.EventDigest != p.EventDigest || receipt.PublicationDigest != p.PublicationDigest {
				return decisionConflict()
			}
			out = daemonproto.OutsideDecisionSelectionAuthorizeResult{Version: 1, ProviderNamespace: namespace, Receipt: receipt}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO decision_run_authorizations(provider_namespace,repo_root,admission_key,run_id) VALUES(?,?,?,?) ON CONFLICT(provider_namespace,repo_root,admission_key,run_id) DO NOTHING`, namespace, key.RepoRoot, binding.Run.ProviderAdmissionKey, binding.Run.RunID); err != nil {
			return err
		}
		receipt := daemonproto.OutsideDecisionSelectionReceipt{Version: 1, ReceiptID: uuid.NewString(), AuthorityNamespace: namespace, Source: source, OutcomeID: p.OutcomeID, EventID: p.Event.EventID, Sequence: p.Event.Sequence, EventDigest: p.EventDigest, PublicationDigest: p.PublicationDigest, AuthorizedAt: l.mutationNow(ctx)}
		body, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		if _, err = daemonproto.DecodeOutsideDecisionSelectionReceipt(body); err != nil {
			return err
		}
		sourceBody, err := json.Marshal(source)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO decision_selection_authorizations(receipt_id,provider_namespace,repo_root,admission_key,run_id,attempt,outcome_id,event_id,sequence,event_digest,publication_digest,source,receipt) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, receipt.ReceiptID, namespace, key.RepoRoot, binding.Run.ProviderAdmissionKey, binding.Run.RunID, strconv.FormatUint(binding.Run.Attempt, 10), p.OutcomeID, p.Event.EventID, strconv.FormatUint(p.Event.Sequence, 10), p.EventDigest, p.PublicationDigest, sourceBody, body)
		if isUniqueConstraintError(err) {
			return decisionConflict()
		}
		if err != nil {
			return err
		}
		out = daemonproto.OutsideDecisionSelectionAuthorizeResult{Version: 1, ProviderNamespace: namespace, Receipt: receipt}
		return nil
	})
	if err != nil {
		return daemonproto.OutsideDecisionSelectionAuthorizeResult{}, err
	}
	return out, nil
}

func (s *SQLiteStore) ReadDecisionSelection(ctx context.Context, p daemonproto.OutsideDecisionSelectionReadParams, auth storage.DecisionHistoryAuthorizer) (out daemonproto.OutsideDecisionSelectionReadResult, err error) {
	if auth == nil {
		return out, decisionConflict()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeOutsideDecisionSelectionReadParams(raw)
	if err != nil {
		return out, err
	}
	if err = auth.AuthorizeDecisionHistory(ctx, p.Reader.Source); err != nil {
		return out, err
	}
	namespace, err := queueDedupNamespace(ctx, s.db)
	if err != nil {
		return out, err
	}
	source := p.Reader.Source
	if namespace != p.ExpectedProviderNamespace {
		return out, ErrDedupNamespaceMismatch
	}
	if source.Kind != "worker" || source.Admission == nil || source.Admission.RepoRoot != s.projectRoot {
		return out, decisionConflict()
	}
	key := source.Admission
	var body []byte
	err = s.db.QueryRowContext(ctx, `SELECT receipt FROM decision_selection_authorizations WHERE provider_namespace=? AND repo_root=? AND admission_key=? AND run_id=? AND outcome_id=?`, namespace, key.RepoRoot, key.ProviderAdmissionKey, key.RunID, p.OutcomeID).Scan(&body)
	out = daemonproto.OutsideDecisionSelectionReadResult{Version: 1, ProviderNamespace: namespace, Receipts: []daemonproto.OutsideDecisionSelectionReceipt{}}
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	receipt, err := daemonproto.DecodeOutsideDecisionSelectionReceipt(body)
	if err != nil {
		return out, err
	}
	if !reflect.DeepEqual(source, receipt.Source) || (p.Reader.ReceiptID != "" && receipt.ReceiptID != p.Reader.ReceiptID) || receipt.OutcomeID != p.OutcomeID || receipt.EventID != p.EventID || receipt.EventDigest != p.EventDigest {
		return out, decisionConflict()
	}
	out.Found = true
	out.Receipts = append(out.Receipts, receipt)
	return out, nil
}
