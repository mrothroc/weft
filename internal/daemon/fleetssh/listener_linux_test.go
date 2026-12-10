package fleetssh

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func listeningPorts(pid int) ([]int, error) {
	path := fmt.Sprintf("/proc/%d/fd", pid)
	fdDir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fdDir.Close()
	entries, err := fdDir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("no observable FDs for PID %d", pid)
	}
	inodes := make(map[string]bool)
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(path, entry.Name()))
		if err != nil {
			return nil, err
		}
		if inode, ok := strings.CutPrefix(target, "socket:["); ok {
			inode, ok = strings.CutSuffix(inode, "]")
			if _, err := strconv.ParseUint(inode, 10, 64); !ok || err != nil {
				return nil, fmt.Errorf("malformed socket inode for PID %d", pid)
			}
			inodes[inode] = true
		}
	}

	var ports []int
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.Open(table)
		if err != nil {
			return nil, err
		}
		found, parseErr := parseLinuxListeners(data, inodes)
		closeErr := data.Close()
		if parseErr != nil {
			return nil, fmt.Errorf("%s: %w", table, parseErr)
		}
		if closeErr != nil {
			return nil, closeErr
		}
		ports = append(ports, found...)
	}
	return ports, nil
}

func parseLinuxListeners(r io.Reader, inodes map[string]bool) ([]int, error) {
	scan := bufio.NewScanner(r)
	if !scan.Scan() || !strings.Contains(scan.Text(), "local_address") || !strings.Contains(scan.Text(), "inode") {
		return nil, fmt.Errorf("missing TCP table header")
	}
	var ports []int
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 10 {
			return nil, fmt.Errorf("incomplete TCP table row")
		}
		if fields[3] == "0A" && inodes[fields[9]] {
			_, hexPort, ok := strings.Cut(fields[1], ":")
			port, err := strconv.ParseUint(hexPort, 16, 16)
			if !ok || err != nil {
				return nil, fmt.Errorf("malformed local port for listening inode")
			}
			ports = append(ports, int(port))
		}
	}
	return ports, scan.Err()
}
