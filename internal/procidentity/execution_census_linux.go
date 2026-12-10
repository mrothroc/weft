//go:build linux

package procidentity

import (
	"context"
	"os"
	"strconv"

	"wefthq.dev/weft/core/execproc"
)

func linuxCensusPIDs() ([]int, error) {
	rows, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(rows))
	for _, row := range rows {
		pid, err := strconv.Atoi(row.Name())
		if err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func executionCaptureTopology(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return linuxCaptureTopology(ctx, pid, linuxStatFields, linuxBootTimeSeconds, censusExistence)
}
