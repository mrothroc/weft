package procidentity

import (
	"context"
	"errors"
	"strconv"

	"wefthq.dev/weft/core/execproc"
)

func linuxRawSnapshot(ctx context.Context, pids []int, scopes []execproc.ProcessCensusScope, read func(int) ([]string, error), boot func() (int64, error), exists func(int) error) (*rawCensusSnapshot, error) {
	btime, err := boot()
	if err != nil {
		return nil, err
	}
	snapshot := &rawCensusSnapshot{coverage: make(map[int]bool, len(pids))}
	required := append([]int(nil), pids...)
	for _, pid := range pids {
		snapshot.coverage[pid] = true
	}
	for _, scope := range scopes {
		for _, id := range append([]execproc.ProcessIdentity{scope.Leader}, scope.Owned...) {
			if id.PID > 0 && !snapshot.coverage[id.PID] {
				snapshot.coverage[id.PID] = true
				required = append(required, id.PID)
			}
		}
	}
	for _, pid := range required {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fields, err := read(pid)
		var row rawCensusRow
		if err == nil {
			row.birth, err = processStartFromTicks(pid, fields, btime)
			if err == nil {
				row.identity.ParentPID, err = strconv.Atoi(fields[1])
			}
			if err == nil {
				row.identity.Group, err = strconv.Atoi(fields[2])
			}
		}
		if err != nil {
			if err = censusReadError(pid, err, exists); errors.Is(err, ErrProcessGone) {
				continue
			}
			return nil, err
		}
		row.identity.PID = pid
		row.identity.Zombie = fields[0] == "Z"
		snapshot.rows = append(snapshot.rows, row)
		snapshot.topology = append(snapshot.topology, row.identity)
	}
	return snapshot, nil
}
