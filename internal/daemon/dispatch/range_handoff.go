package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runstate"
)

func (p *PreparedDispatch) rangeSource(ctx context.Context) (*runstate.RangeHandoff, error) {
	if p.rangePlan == nil {
		return nil, nil
	}
	def, err := p.workflow.EffectiveDefinition()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(p.workflow.ProcessYAML))
	scope := executor.ScopeTask{ScopeID: p.storeRoot, Subject: executor.RunStateSubject{Owner: p.service.deps.Adhoc.TaskOwner, Store: p.storeID, TaskRef: p.input.TaskID}}
	return runstate.New(filepath.Join(p.storeRoot, ".weft", "daemon.db")).SelectRangePredecessor(ctx, scope, executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: hex.EncodeToString(sum[:])}, p.rangePlan.Range.Entry, p.rangePosition.Claimant, "")
}
func (p *PreparedDispatch) selectRangeSource(ctx context.Context) error {
	if p.rangePlan == nil {
		return nil
	}
	source, err := p.rangeSource(ctx)
	if err != nil {
		return err
	}
	p.rangePredecessor = source
	def, err := p.workflow.EffectiveDefinition()
	if err != nil {
		return err
	}
	admitted := p.rangePlan.States[:len(p.rangePlan.States)-1]
	for _, name := range admitted {
		settings := def.States[name].Execution
		if settings == nil {
			continue
		}
		for _, anchor := range []string{settings.SessionAffinity, settings.IndependentOf} {
			if anchor == "" || slices.Contains(admitted, anchor) {
				continue
			}
			if source == nil {
				return &executor.SessionContinuityError{Reason: "SESSION_AFFINITY_MISSING"}
			}
			// The worker validates each native session from the persisted record
			// after the certified import; the seal is not a session descriptor.
		}
	}
	if source == nil && p.rangePosition.Claimant != "" {
		return &executor.SessionContinuityError{Reason: "SESSION_AFFINITY_MISSING"}
	}
	if source != nil {
		if err := checkSourceOverrides(ctx, p.service.journalAt(p.storeRoot), source.RunID, p.workflow); err != nil {
			return err
		}
		return executor.ValidateManagedStartResult(ctx, p.input.Root, &source.Result)
	}
	return nil
}
func (p *PreparedDispatch) confirmRangeSource(ctx context.Context) error {
	if p.rangePlan == nil {
		return nil
	}
	actual, err := p.rangeSource(ctx)
	if err != nil {
		return err
	}
	expected := p.rangePredecessor
	if expected == nil && actual == nil {
		return nil
	}
	if expected == nil || actual == nil || actual.RunID != expected.RunID || actual.Revision != expected.Revision || actual.StateDigest != expected.StateDigest || actual.ResultDigest != expected.ResultDigest || actual.Terminal != expected.Terminal {
		return executor.ErrContinuityBindingMismatch
	}
	return executor.ValidateManagedStartResult(ctx, p.input.Root, &actual.Result)
}
func (p *PreparedDispatch) rangeAuthor(fallback string) string {
	if p.rangePredecessor != nil {
		return p.rangePredecessor.Context.AuthorRef
	}
	return fallback
}
func (p *PreparedDispatch) executionRange(runID string) *worker.WorkflowRangePlan {
	if p.rangePlan == nil {
		return nil
	}
	plan := *p.rangePlan
	if source := p.rangePredecessor; source != nil {
		c := source.Context
		plan.Import = &executor.ImportRequest{SourceRunID: source.RunID, SourceRevision: source.Revision, TargetRunID: runID, Scope: executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}, AuthorRef: c.AuthorRef, Workflow: c.Workflow, Result: source.ResultArtifact(), HandoffReceipt: source.Terminal.OperationID + ":" + source.Terminal.Digest}
	}
	return &plan
}
