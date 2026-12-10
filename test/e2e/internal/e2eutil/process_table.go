package e2eutil

import (
	"fmt"
	"strconv"
	"strings"
)

// parseProcessTable rejects partial observations rather than silently dropping
// rows whose descendants might still be running. Blank trailing lines are fine.
// State and command are informational: macOS can report undocumented transitional
// states such as ?N and empty commands during exec/exit. Retain those rows alive;
// only the existing Z-prefix interpretation marks a zombie.
func parseProcessTable(out []byte) (map[int]processInfo, error) {
	table := map[int]processInfo{}
	for number, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			return nil, fmt.Errorf("malformed ps row %d", number+1)
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid < 0 {
			return nil, fmt.Errorf("malformed ps pid at row %d", number+1)
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil || ppid < 0 {
			return nil, fmt.Errorf("malformed ps ppid at row %d", number+1)
		}
		pgid, err := strconv.Atoi(fields[2])
		if err != nil || pgid < 0 {
			return nil, fmt.Errorf("malformed ps pgid at row %d", number+1)
		}
		if _, duplicate := table[pid]; duplicate {
			return nil, fmt.Errorf("duplicate ps pid %d", pid)
		}
		table[pid] = processInfo{ppid: ppid, pgid: pgid, state: fields[3], command: strings.Join(fields[4:], " ")}
	}
	if err := validateProcessObservation(table); err != nil {
		return nil, err
	}
	return table, nil
}

func validateProcessObservation(table map[int]processInfo) error {
	if len(table) == 0 {
		return fmt.Errorf("empty process-table observation")
	}
	for pid, info := range table {
		if pid < 0 || info.ppid < 0 || info.pgid < 0 {
			return fmt.Errorf("malformed process-table observation for pid %d", pid)
		}
	}
	return nil
}
