//go:build darwin

package procidentity

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func executionCensus(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	return executionCensusWithRecorder(ctx, nil)
}

func executionCensusWithRecorder(ctx context.Context, r *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, error) {
	return darwinCensus(ctx, r, func(ctx context.Context) ([]unix.KinfoProc, error) {
		return fetchDarwinProcessList(ctx, darwinProcessTableSysctl, r)
	}, darwinProcessSnapshot, darwinProcessProjection)
}

// darwinCensus is the one full census pipeline, whether recorded or ordinary.
// Its acquisition/decode prefix is also the periodic sampler's snapshot path.
func darwinCensus(ctx context.Context, r *execproc.CensusDiagnosticRecorder, list func(context.Context) ([]unix.KinfoProc, error), decode func(context.Context, []unix.KinfoProc) (*rawCensusSnapshot, error), project func(context.Context, *rawCensusSnapshot) ([]execproc.ProcessIdentity, error)) ([]execproc.ProcessIdentity, error) {
	snapshot, err := darwinCensusSnapshot(ctx, r, list, decode)
	if err != nil {
		return nil, err
	}
	r.Begin(execproc.CensusProjection)
	rows, err := project(ctx, snapshot.(*rawCensusSnapshot))
	r.End(execproc.CensusProjection)
	return rows, err
}

func darwinProcessProjection(ctx context.Context, snapshot *rawCensusSnapshot) ([]execproc.ProcessIdentity, error) {
	return snapshot.project(ctx, timefmt.Format)
}

func darwinCensusRows(ctx context.Context, rows []unix.KinfoProc, start func(int, *unix.KinfoProc) (time.Time, error), exists func(int) error) ([]execproc.ProcessIdentity, error) {
	snapshot, err := darwinRawSnapshot(ctx, rows, start, exists)
	if err != nil {
		return nil, err
	}
	return snapshot.project(ctx, timefmt.Format)
}
