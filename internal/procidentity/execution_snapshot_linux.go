//go:build linux

package procidentity

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func executionSnapshot(ctx context.Context, scopes []execproc.ProcessCensusScope) (execproc.ProcessCensusSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pids, err := linuxCensusPIDs()
	if err != nil {
		return nil, censusListError(err)
	}
	snapshot, err := linuxRawSnapshot(ctx, pids, scopes, linuxStatFields, linuxBootTimeSeconds, censusExistence)
	if err != nil {
		return nil, err
	}
	snapshot.visibility = func(ctx context.Context, rows []execproc.ProcessIdentity) error {
		return scopedGroupVisibilityWithProcView(ctx, rows, func(group int) error {
			err := unix.Kill(-group, 0)
			if errors.Is(err, unix.ESRCH) {
				return ErrProcessGone
			}
			return err
		}, func(ctx context.Context) (bool, error) { return readProcViewComplete(ctx, os.ReadFile) })
	}
	return snapshot, nil
}

func executionCensus(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	var scopes []execproc.ProcessCensusScope
	if scope, ok := execproc.CensusScopeFromContext(ctx); ok {
		scopes = append(scopes, scope)
	}
	snapshot, err := executionSnapshot(ctx, scopes)
	if err != nil {
		return nil, err
	}
	return snapshot.(*rawCensusSnapshot).project(ctx, timefmt.Format)
}
