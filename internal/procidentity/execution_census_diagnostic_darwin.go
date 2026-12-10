//go:build darwin

package procidentity

import (
	"context"

	"wefthq.dev/weft/core/execproc"
)

var _ execproc.ProcessCensusDiagnosticProbe = ExecutionProbe{}

// CensusWithDiagnostics records the ordinary fresh census pipeline. No per-row
// instrumentation or runtime reader runs.
func (ExecutionProbe) CensusWithDiagnostics(ctx context.Context, r *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, error) {
	return executionCensusWithRecorder(ctx, r)
}
