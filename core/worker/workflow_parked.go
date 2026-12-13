package worker

import (
	"context"
	"strings"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func parkedFactory(factory executor.Provisioner, l *executor.TaskLease) (executor.Provisioner, error) {
	if l.ParkedStart == nil {
		return factory, nil
	}
	if err := l.ParkedStart.Validate(*l); err != nil {
		return nil, err
	}
	managed, ok := factory.(executor.ManagedStartProvisioner)
	if !ok {
		return nil, executor.ErrContinuityHandoffUnavailable
	}
	return managed.WithManagedStart(l.ParkedStart.Result)
}

// The source branch can move between allocation and import. Check it against
// the actual new workspace, never a repository selected by the grant.
func (w *WorkflowRunner) admitParked(ctx context.Context, l *executor.TaskLease, ws *executor.Workspace, def *process.ProcessDefinition, current string, mode executor.ExecutionMode) error {
	p, id := l.ParkedStart, ws.ManagedIdentity
	if id == nil || id.RunID != l.Run.RunID || id.Lease != l.Run.Lease || id.RepositoryCommonDir != p.Result.RepositoryCommonDir ||
		id.BaseCommit != p.Result.HeadCommit || id.Branch == p.Result.Branch || p.Cursor != current || !def.WorkStates()[p.Origin] {
		return executor.ErrContinuityBindingMismatch
	}
	if _, ok := def.States[current]; !ok {
		return executor.ErrContinuityBindingMismatch
	}
	if err := p.CheckWorkspace(ctx, ws, l.Run.Lease); err != nil {
		return err
	}
	for _, state := range def.States {
		settings := state.Execution
		if mode == executor.ExecutionLegacy && (settings != nil || len(state.Outputs) > 0) {
			return executor.ErrContinuityBindingMismatch
		}
		if p.Transfer == executor.ParkProvenance && (len(state.Outputs) > 0 || settings != nil && (settings.SessionAffinity != "" || settings.IndependentOf != "")) {
			return executor.ErrContinuityHandoffUnavailable
		}
	}
	if mode == executor.ExecutionLegacy && p.Transfer == executor.ParkLegacy {
		return nil
	}
	if mode != executor.ExecutionStaged {
		return executor.ErrContinuityBindingMismatch
	}
	return w.importParked(ctx, l, def)
}

func (w *WorkflowRunner) importParked(ctx context.Context, l *executor.TaskLease, def *process.ProcessDefinition) error {
	if w.runStates == nil {
		return executor.ErrContinuityHandoffUnavailable
	}
	c, err := w.runStates.ExecutionContext(ctx)
	if err != nil {
		return err
	}
	if !c.Run.Equal(l.Run) || c.ExecutionID != l.ExecutionID || c.Workflow.Name != def.Name || c.Workflow.Version != def.Version {
		return executor.ErrContinuityBindingMismatch
	}
	p := l.ParkedStart
	request, err := p.ImportRequest(c)
	if err != nil {
		return err
	}
	digest := executor.RunStateImportDigest(request)
	receipt, err := w.runStates.Import(ctx, request)
	if err != nil {
		return err
	}
	if receipt.RunID != p.TargetRunID || receipt.Revision != 1 || receipt.Digest != digest {
		return executor.ErrContinuityBindingMismatch
	}
	w.stateStarted = true
	state, err := w.runStates.Load(ctx, p.TargetRunID)
	if err != nil {
		return err
	}
	stored := state.Context
	if state.RunID != p.TargetRunID || state.Revision != 1 || state.ImportDigest != digest ||
		state.ImportedFrom != p.SourceRunID || state.ImportedRevision != p.SourceRevision || len(state.StageVisits) != 0 ||
		stored.Subject != c.Subject || stored.ScopeID != c.ScopeID || stored.AuthorRef != c.AuthorRef || stored.Workflow != c.Workflow || stored.ExecutionID != c.ExecutionID ||
		state.ReservedFor != "" || state.ReservationDigest != "" {
		return executor.ErrContinuityBindingMismatch
	}
	if p.Transfer == executor.ParkProvenance && (len(state.AffinitySessions) > 0 || len(state.ImportedOutputs) > 0) {
		return executor.ErrContinuityBindingMismatch
	}
	if settings := def.States[p.Origin].Execution; settings != nil && settings.SessionAffinity == p.Origin {
		if _, ok := state.AffinitySessions[p.Origin]; !ok {
			return continuity("SESSION_AFFINITY_MISSING")
		}
	}
	return nil
}

// Native adapters additionally verify their own version and retained locator.
func checkParkedSession(s executor.AffinitySession, stage *executor.StageExecution, principal, scope string) error {
	if s.SessionID == "" || strings.HasPrefix(s.SessionID, "-") || strings.ContainsAny(s.SessionID, "\x00\r\n") ||
		s.AdapterVersion == "" || s.Principal != principal || s.PortabilityScope != scope || s.Engine != stage.Engine ||
		s.SettingsDigest == "" || stage.Adapter == "pi" && (s.Locator == "" || s.Digest == "") {
		return continuity("SESSION_CONTEXT_TRANSFER_UNAVAILABLE")
	}
	return nil
}
