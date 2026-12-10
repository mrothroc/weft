//go:build darwin

package procidentity

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

func executionSnapshot(ctx context.Context, _ []execproc.ProcessCensusScope) (execproc.ProcessCensusSnapshot, error) {
	return darwinCensusSnapshot(ctx, nil, darwinProcessList, darwinProcessSnapshot)
}

func darwinProcessList(ctx context.Context) ([]unix.KinfoProc, error) {
	return fetchDarwinProcessList(ctx, darwinProcessTableSysctl, nil)
}

func darwinProcessSnapshot(ctx context.Context, rows []unix.KinfoProc) (*rawCensusSnapshot, error) {
	return darwinRawSnapshot(ctx, rows, darwinStart, censusExistence)
}

// darwinCensusSnapshot owns table acquisition, error classification and row decoding
// for direct censuses and periodic snapshots. A nil recorder only checks nil.
func darwinCensusSnapshot(ctx context.Context, r *execproc.CensusDiagnosticRecorder, list func(context.Context) ([]unix.KinfoProc, error), decode func(context.Context, []unix.KinfoProc) (*rawCensusSnapshot, error)) (execproc.ProcessCensusSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.Begin(execproc.CensusAcquisition)
	rows, err := list(ctx)
	r.End(execproc.CensusAcquisition)
	if err != nil {
		return nil, censusListError(err)
	}
	r.Begin(execproc.CensusDecode)
	snapshot, err := decode(ctx, rows)
	r.End(execproc.CensusDecode)
	return snapshot, err
}

func darwinRawSnapshot(ctx context.Context, rows []unix.KinfoProc, start func(int, *unix.KinfoProc) (time.Time, error), exists func(int) error) (*rawCensusSnapshot, error) {
	snapshot := &rawCensusSnapshot{foreignErrors: true, rows: make([]rawCensusRow, 0, len(rows)), topology: make([]execproc.ProcessIdentity, 0, len(rows))}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := execproc.ProcessIdentity{PID: int(row.Proc.P_pid), Group: int(row.Eproc.Pgid), ParentPID: int(row.Eproc.Ppid), Zombie: row.Proc.P_stat == darwinSZOMB}
		snapshot.topology = append(snapshot.topology, id)
		if id.PID <= 0 {
			continue
		}
		birth, err := start(id.PID, &row)
		if err != nil {
			err = censusReadError(id.PID, err, exists)
		}
		snapshot.rows = append(snapshot.rows, rawCensusRow{identity: id, birth: birth, err: err})
	}
	return snapshot, nil
}
