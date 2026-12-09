package runstate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
)

// InspectEngineFailure reads the last stage visit's terminal preparation. Its
// result does not certify that the provider accepted a terminal report.
func (s *Store) InspectEngineFailure(ctx context.Context, runID string) (uint64, *executor.FailureDiagnostic, error) {
	inspection, err := s.InspectTerminal(ctx, runID)
	if err != nil || inspection.Diagnostic == nil {
		return 0, nil, err
	}
	return inspection.Attempt, inspection.Diagnostic, nil
}

// InspectTerminal reads the last stage visit's prepared terminal: its attempt,
// kind and, for a fail, the bounded reason plus the engine-exit diagnostic when
// the reason carries one. A zero attempt means no terminal was prepared. Its
// result does not certify that the provider accepted a terminal report.
func (s *Store) InspectTerminal(ctx context.Context, runID string) (executor.TerminalInspection, error) {
	var none executor.TerminalInspection
	state, err := s.inspectRunState(ctx, runID)
	if errors.Is(err, ErrNotFound) {
		return none, nil
	}
	if err != nil || len(state.StageVisits) == 0 {
		return none, err
	}
	visit := state.StageVisits[len(state.StageVisits)-1]
	terminal := visit.Termination
	if terminal == nil {
		return none, nil
	}
	inspection := executor.TerminalInspection{Attempt: visit.Attempt, Kind: string(terminal.Kind)}
	if terminal.Kind != executor.TerminalReportFail {
		return inspection, nil
	}
	inspection.Reason, _ = executor.NormalizeFailureMessage(terminal.Reason)
	reason := terminal.Reason
	if diagnostic := executor.EngineExitDiagnosticFromReason(reason); diagnostic != nil {
		reason = diagnostic.Reason
	}
	if executor.IsEngineExitReason(reason) {
		inspection.Diagnostic = &executor.FailureDiagnostic{
			Reason: reason, Message: terminal.Message, MessageTruncated: terminal.MessageTruncated,
		}
	}
	return inspection, nil
}

// InspectLandingAuthor attributes an existing stage visit to the confirmed
// receipt's acquisition. Flat runs and attempts without recorded visits have
// no stage attribution.
func (s *Store) InspectLandingAuthor(ctx context.Context, source string, binding executor.LeaseBinding) (string, error) {
	state, err := s.inspectRunState(ctx, binding.Run.RunID)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(binding.Lease.Token))
	fingerprint := hex.EncodeToString(sum[:])
	for _, visit := range state.StageVisits {
		if visit.Attempt != binding.Run.Attempt {
			continue
		}
		if state.Context.ScopeID != source || state.Context.Subject.TaskRef != binding.TaskID ||
			visit.Generation != binding.Lease.Generation || visit.ExecutionID != binding.ExecutionID ||
			visit.GrantFingerprint != fingerprint {
			return "", executor.ErrContinuityBindingMismatch
		}
		return state.Context.AuthorRef, nil
	}
	return "", nil
}

func (s *Store) inspectRunState(ctx context.Context, runID string) (executor.RunState, error) {
	var none executor.RunState
	if !filepath.IsAbs(s.path) {
		return none, errors.New("run-state locator must be absolute")
	}
	if _, err := os.Stat(s.path); errors.Is(err, os.ErrNotExist) {
		return none, ErrNotFound
	} else if err != nil {
		return none, err
	}
	db, err := sql.Open("sqlite", s.connectionURI("ro"))
	if err != nil {
		return none, err
	}
	defer func() { _ = db.Close() }()
	if err := checkReadSchema(ctx, db); err != nil {
		return none, err
	}
	return load(ctx, db, runID)
}
