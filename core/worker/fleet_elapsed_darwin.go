package worker

import (
	"time"

	"golang.org/x/sys/unix"
)

func fleetElapsedTime() (time.Duration, error) {
	// Darwin's CLOCK_MONOTONIC_RAW includes sleep and excludes wall-time
	// adjustments (clock_gettime(3)). x/sys calls libSystem without cgo.
	var ts unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_MONOTONIC_RAW, &ts)
	return time.Duration(ts.Sec)*time.Second + time.Duration(ts.Nsec), err
}
