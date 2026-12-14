package runstate

import (
	"context"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// ParkedSource checks the terminal visit against the producer's acquisition.
// A completed work visit can also park while its outgoing gate is evaluated.
func (s *Store) ParkedSource(ctx context.Context, src daemonproto.ContinuationSource, root string) (executor.RunState, string, error) {
	state, err := s.read(ctx, src.Evidence.RunID)
	if err != nil {
		return state, "", err
	}
	digest, err := checkParkedSource(state, src, root)
	return state, digest, err
}
func checkParkedSource(state executor.RunState, src daemonproto.ContinuationSource, root string) (string, error) {
	c, e := state.Context, src.Evidence
	if !e.Valid() || state.RunID != e.RunID || state.ReservedFor != "" || c.ScopeID != root || c.Subject != (executor.RunStateSubject{Owner: src.Owner, Store: src.Store, TaskRef: src.TaskID}) || c.Workflow.SHA256 != e.DefinitionSHA256 || c.ExecutionID != e.ExecutionID || len(state.StageVisits) == 0 {
		return "", executor.ErrContinuityBindingMismatch
	}
	for i, v := range state.StageVisits {
		if i == len(state.StageVisits)-1 {
			if v.Stage != src.Origin || v.ExecutionID != e.ExecutionID || v.Attempt != e.Attempt || v.Generation != e.Generation {
				return "", executor.ErrContinuityBindingMismatch
			}
			if v.Status == "aborted" && v.Termination != nil && v.Termination.Kind == executor.TerminalReportEscalate && v.Termination.Reason == executor.EscalationReasonHumanReviewRequest {
				continue
			}
		}
		if v.Status != "complete" {
			return "", ErrConflict
		}
	}
	return rangeDigest(state)
}

// ParkedWriter keeps range certification separate from parked authorization.
type ParkedWriter struct {
	*Writer
	Plan  daemonproto.ContinuationPlan
	Start executor.ParkedStart
}

func (w ParkedWriter) Import(ctx context.Context, r executor.ImportRequest) (executor.RunStateReceipt, error) {
	expected, err := w.Start.ImportRequest(w.context)
	p := w.Plan
	digest, planErr := daemonproto.ContinuationPlanDigest(p)
	if err != nil || planErr != nil || expected != r || p.Source.Evidence.RunID != r.SourceRunID || p.SourceRevision != r.SourceRevision || p.Placement != w.context.Run.Placement || p.Transfer != w.Start.Transfer || digest != r.HandoffReceipt || p.Source.Head != w.Start.Result.HeadCommit || p.Source.Branch != w.Start.Result.Branch {
		return executor.RunStateReceipt{}, executor.ErrContinuityBindingMismatch
	}
	return w.importState(ctx, r, &p)
}
func (w *Writer) checkParkedImport(state executor.RunState, p daemonproto.ContinuationPlan) error {
	digest, err := checkParkedSource(state, p.Source, w.context.ScopeID)
	if err != nil {
		return err
	}
	if digest != p.SourceDigest || p.Visit != uint64(len(state.StageVisits)) || state.Context.Workflow != w.context.Workflow || p.Transfer == executor.ParkContext && !sameSubject(state.Context, w.context) {
		return executor.ErrContinuityBindingMismatch
	}
	return nil
}
