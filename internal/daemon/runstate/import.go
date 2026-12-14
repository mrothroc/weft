package runstate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// Import accepts an explicit certified handoff only. Selection and provider
// certification belong to the range consumer and its injected verifier.
func (w *Writer) Import(ctx context.Context, r executor.ImportRequest) (executor.RunStateReceipt, error) {
	if w.verifier == nil {
		return executor.RunStateReceipt{}, executor.ErrContinuityHandoffUnavailable
	}
	if r.TargetRunID != w.context.Run.RunID || r.SourceRunID == r.TargetRunID || r.SourceRevision == 0 || r.Scope.ScopeID != w.context.ScopeID || r.Scope.Subject != w.context.Subject || r.AuthorRef != w.context.AuthorRef || r.Workflow != w.context.Workflow {
		return executor.RunStateReceipt{}, executor.ErrContinuityBindingMismatch
	}
	if r.HandoffReceipt == "" {
		return executor.RunStateReceipt{}, executor.ErrContinuityHandoffUnavailable
	}
	v, err := w.verifier.Verify(ctx, r)
	if err != nil {
		return executor.RunStateReceipt{}, err
	}
	if !v.RangeCompleted || v.SourceRunID != r.SourceRunID || v.SourceRevision != r.SourceRevision || v.Target != r.Scope || v.AuthorRef != r.AuthorRef || v.Workflow != r.Workflow || v.Result != r.Result {
		return executor.RunStateReceipt{}, executor.ErrContinuityBindingMismatch
	}
	return w.importState(ctx, r, nil)
}
func (w *Writer) importState(ctx context.Context, r executor.ImportRequest, park *daemonproto.ContinuationPlan) (executor.RunStateReceipt, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return executor.RunStateReceipt{}, err
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	receipt := executor.RunStateReceipt{RunID: r.TargetRunID, Revision: 1, Digest: digest}
	err = w.mutate(ctx, digest, func(conn *sql.Conn) error {
		if verifier, ok := w.verifier.(interface {
			verifyTransaction(context.Context, rowReader, executor.ImportRequest) (executor.VerifiedHandoff, error)
		}); ok && park == nil {
			if _, err := verifier.verifyTransaction(ctx, conn, r); err != nil {
				return err
			}
		}
		source, err := load(ctx, conn, r.SourceRunID)
		if err != nil {
			return err
		}
		if park == nil && !sameSubject(source.Context, w.context) {
			return executor.ErrContinuityBindingMismatch
		}
		target, targetErr := load(ctx, conn, r.TargetRunID)
		if source.ReservedFor != "" {
			if source.ReservedFor == r.TargetRunID && source.ReservationDigest == digest && targetErr == nil && target.ImportDigest == digest {
				return nil
			}
			return ErrConflict
		}
		if source.Revision != r.SourceRevision || !errors.Is(targetErr, ErrNotFound) {
			return ErrConflict
		}
		if park != nil {
			if err = w.checkParkedImport(source, *park); err != nil {
				return err
			}
		} else {
			for _, visit := range source.StageVisits {
				if visit.Status != "complete" {
					return ErrConflict
				}
			}
		}
		source.ReservedFor = r.TargetRunID
		source.ReservationDigest = digest
		source.Revision++
		if err = save(ctx, conn, source, r.SourceRevision, false); err != nil {
			return err
		}
		outputs := append([]executor.ImportedOutput(nil), source.ImportedOutputs...)
		for _, visit := range source.StageVisits {
			if visit.Output.Reference != "" || visit.Output.Digest != "" {
				outputs = append(outputs, executor.ImportedOutput{SourceRunID: source.RunID, State: visit.Stage, Visit: visit.Number, Artifact: visit.Output})
			}
		}
		target = executor.RunState{ImportedOutputs: outputs, SchemaVersion: 1, RunID: r.TargetRunID, Revision: 1, Context: w.context, AffinitySessions: source.AffinitySessions, StageVisits: []executor.RunStateVisit{}, ImportedFrom: r.SourceRunID, ImportedRevision: r.SourceRevision, ImportDigest: digest, Result: r.Result}
		if park != nil && park.Transfer == executor.ParkProvenance {
			target.ImportedOutputs = nil
			target.AffinitySessions = map[string]executor.AffinitySession{}
		}
		return save(ctx, conn, target, 0, true)
	})
	if err != nil {
		return executor.RunStateReceipt{}, err
	}
	return receipt, nil
}
