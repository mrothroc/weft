package mcp

import (
	"context"

	"wefthq.dev/weft/internal/daemon/environmentreport"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// PendingEscalationReader supplies the app-composed reader or builds one for
// standalone tool callers that supply the same optional daemon collaborators.
func (d DaemonToolDeps) PendingEscalationReader() *escalation.PendingReader {
	if d.PendingEscalations != nil {
		if d.EnvironmentProblems != nil {
			d.PendingEscalations.WithEnvironmentProblems(environmentreport.PendingSource{Reader: d.EnvironmentProblems})
		}
		return d.PendingEscalations
	}
	var title func(context.Context, string) (string, error)
	if d.DispatchDeps != nil && d.DispatchDeps.Lifecycle != nil {
		lifecycle := d.DispatchDeps.Lifecycle
		title = func(ctx context.Context, id string) (string, error) {
			item, err := lifecycle.Get(ctx, id)
			if err != nil || item == nil {
				return "", err
			}
			return item.Title, nil
		}
	}
	reader := escalation.NewPendingReader(d.EscalationProvider, title, d.ValidateBindings)
	if d.EnvironmentProblems != nil {
		reader.WithEnvironmentProblems(environmentreport.PendingSource{Reader: d.EnvironmentProblems})
	}
	return reader
}
