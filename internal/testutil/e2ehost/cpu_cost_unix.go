//go:build darwin || linux

package e2ehost

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func cpuHardware() (string, error) {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/cpuinfo")
		if err != nil {
			return "", fmt.Errorf("read CPU identity: %w", err)
		}
		return linuxCPUHardware(string(data))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "hw.model", "machdep.cpu.brand_string").Output()
	if err != nil {
		return "", fmt.Errorf("read Darwin CPU identity: %w", err)
	}
	model, brand, ok := strings.Cut(strings.TrimSpace(string(output)), "\n")
	if !ok || model == "" || brand == "" || strings.Contains(brand, "\n") {
		return "", fmt.Errorf("invalid Darwin CPU identity: %q", output)
	}
	return fmt.Sprintf("hw.model=%s machdep.cpu.brand_string=%s", model, brand), nil
}

func processCPUTime() (time.Duration, error) {
	var total time.Duration
	for _, who := range []int{unix.RUSAGE_SELF, unix.RUSAGE_CHILDREN} {
		var usage unix.Rusage
		if err := unix.Getrusage(who, &usage); err != nil {
			return 0, err
		}
		total += time.Duration(usage.Utime.Nano()) + time.Duration(usage.Stime.Nano())
	}
	return total, nil
}
