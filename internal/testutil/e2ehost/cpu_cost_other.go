//go:build !darwin && !linux

package e2ehost

import (
	"fmt"
	"runtime"
	"time"
)

func cpuHardware() (string, error) {
	return "", fmt.Errorf("CPU identity unsupported on %s", runtime.GOOS)
}

func processCPUTime() (time.Duration, error) {
	return 0, fmt.Errorf("CPU accounting unsupported on %s", runtime.GOOS)
}
