package procidentity

import (
	"bufio"
	"bytes"
	"context"
	"strconv"
	"strings"
)

func readProcViewComplete(ctx context.Context, read func(string) ([]byte, error)) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	data, err := read("/proc/self/mountinfo")
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return procViewComplete(data), nil
}

// procViewComplete requires one unambiguous, unrestricted proc mount at /proc.
// Any malformed record or option leaves visibility unproven.
func procViewComplete(data []byte) bool {
	return procViewCompleteWithMountCheck(data, nil)
}

func procViewCompleteWithMountCheck(data []byte, allowChildMount func(string) bool) bool {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	found := false
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		separator := -1
		for i, field := range fields {
			if field == "-" {
				if separator != -1 {
					return false
				}
				separator = i
			}
		}
		if separator < 6 || len(fields) != separator+4 {
			return false
		}
		if !mountInfoNumber(fields[0], true) || !mountInfoNumber(fields[1], false) {
			return false
		}
		device := strings.Split(fields[2], ":")
		if len(device) != 2 || !mountInfoNumber(device[0], false) || !mountInfoNumber(device[1], false) {
			return false
		}
		if !strings.HasPrefix(fields[3], "/") || !strings.HasPrefix(fields[4], "/") {
			return false
		}
		mountHidepid, mountHasHidepid, ok := mountInfoOptions(fields[5])
		if !ok {
			return false
		}
		superHidepid, superHasHidepid, ok := mountInfoOptions(fields[separator+3])
		if !ok {
			return false
		}
		if fields[4] != "/proc" {
			if allowChildMount != nil && strings.HasPrefix(fields[4], "/proc/") && !allowChildMount(fields[4]) {
				return false
			}
			continue
		}
		if found || fields[3] != "/" || fields[separator+1] != "proc" {
			return false
		}
		found = true
		if mountHasHidepid && superHasHidepid {
			return false
		}
		hidepid := mountHidepid
		if superHasHidepid {
			hidepid = superHidepid
		}
		if (mountHasHidepid || superHasHidepid) && hidepid != "0" && hidepid != "off" {
			return false
		}
	}
	return scanner.Err() == nil && found
}

func mountInfoNumber(value string, positive bool) bool {
	if value == "" {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(value, 10, 64)
	return err == nil && (!positive || n > 0)
}

func mountInfoOptions(value string) (hidepid string, present, valid bool) {
	for _, option := range strings.Split(value, ",") {
		key, val, hasValue := strings.Cut(option, "=")
		if key == "" || (hasValue && (val == "" || strings.Contains(val, "="))) {
			return "", false, false
		}
		if key != "hidepid" {
			continue
		}
		if present || !hasValue {
			return "", false, false
		}
		hidepid, present = val, true
	}
	return hidepid, present, true
}
