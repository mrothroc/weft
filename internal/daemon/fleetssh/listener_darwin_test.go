package fleetssh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func listeningPorts(pid int) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pidText := strconv.Itoa(pid)
	visibility := exec.CommandContext(ctx, "/usr/sbin/lsof", "-a", "-p", pidText, "-d", "cwd", "-Fp")
	visibility.Env = append(os.Environ(), "LC_ALL=C")
	// lsof always emits the file-descriptor ("f") field after the PID line.
	if out, err := visibility.CombinedOutput(); err != nil || strings.Split(strings.TrimSpace(string(out)), "\n")[0] != "p"+pidText {
		return nil, fmt.Errorf("cannot observe PID %d with lsof: %v: %s", pid, err, out)
	}
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-p", pidText, "-iTCP", "-sTCP:LISTEN", "-Fpn")
	cmd.Env = visibility.Env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case stderr.Len() != 0:
		return nil, fmt.Errorf("lsof listener census: %s", stderr.String())
	case len(out) == 0 && errors.As(err, &exit) && exit.ExitCode() == 1:
		return nil, nil // lsof reports no matching descriptors.
	case err != nil:
		return nil, fmt.Errorf("lsof listener census: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 || lines[0] != "p"+pidText {
		return nil, fmt.Errorf("missing lsof PID or listening descriptor")
	}
	var ports []int
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "f") {
			continue // descriptor number; the following "n" line carries the address.
		}
		if !strings.HasPrefix(line, "n") {
			return nil, fmt.Errorf("unexpected lsof field in listener census")
		}
		i := strings.LastIndex(line, ":")
		if i < 0 {
			return nil, fmt.Errorf("missing lsof local port")
		}
		port, err := strconv.ParseUint(line[i+1:], 10, 16)
		if err != nil {
			return nil, fmt.Errorf("malformed lsof local port: %w", err)
		}
		ports = append(ports, int(port))
	}
	return ports, nil
}
