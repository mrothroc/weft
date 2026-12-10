//go:build linux

package procidentity

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// probe reads a linux process's start time and executable path from /proc,
// cgo-free. The exe path is the /proc/<pid>/exe symlink; the start time is
// reconstructed from the system boot time (/proc/stat btime) plus the process
// starttime field expressed in USER_HZ ticks.
func probe(pid int) (Identity, error) {
	return probeLinuxWith(pid, os.Readlink, linuxStatFields, linuxStartTimeFromFields, goneOrErr)
}

func linuxStartTime(pid int) (time.Time, error) {
	fields, err := linuxStatFields(pid)
	if err != nil {
		return time.Time{}, err
	}
	return linuxStartTimeFromFields(pid, fields)
}
func linuxStatFields(pid int) ([]string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, fmt.Errorf("procidentity: read stat for pid %d: %w", pid, err)
	}
	// Field 2 (comm) is wrapped in parentheses and may itself contain spaces
	// and ')'. Parse from the LAST ')' so splitting the remaining fields on
	// whitespace stays correct regardless of the executable name.
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 || end+1 >= len(s) {
		return nil, fmt.Errorf("procidentity: malformed stat for pid %d", pid)
	}
	fields := strings.Fields(s[end+1:])
	// The slice after comm starts at field 3 (state). starttime is field 22,
	// i.e. index 22-3 = 19 here.
	const starttimeIdx = 19
	if len(fields) <= starttimeIdx {
		return nil, fmt.Errorf("procidentity: stat for pid %d has too few fields", pid)
	}
	return fields, nil
}

func linuxStartTimeFromFields(pid int, fields []string) (time.Time, error) {
	btime, err := linuxBootTimeSeconds()
	if err != nil {
		return time.Time{}, err
	}
	return processStartFromTicks(pid, fields, btime)
}

func linuxBootTimeSeconds() (int64, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, fmt.Errorf("procidentity: read /proc/stat: %w", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			btime, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("procidentity: parse btime: %w", err)
			}
			return btime, nil
		}
	}
	return 0, fmt.Errorf("procidentity: btime not found in /proc/stat")
}
