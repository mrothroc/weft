package runstate

import (
	"context"
	"database/sql"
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
	if !filepath.IsAbs(s.path) {
		return none, errors.New("run-state locator must be absolute")
	}
	if _, err := os.Stat(s.path); errors.Is(err, os.ErrNotExist) {
		return none, nil
	} else if err != nil {
		return none, err
	}
	db, err := sql.Open("sqlite", s.connectionURI("ro"))
	if err != nil {
		return none, err
	}
	defer func() { _ = db.Close() }()
	if err := checkReadSchema(ctx, db); errors.Is(err, ErrNotFound) {
		return none, nil
	} else if err != nil {
		return none, err
	}
	state, err := load(ctx, db, runID)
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
