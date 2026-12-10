package worker

import (
	"time"

	"golang.org/x/sys/unix"
)

func fleetElapsedTime() (time.Duration, error) {
	var ts unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts)
	return time.Duration(ts.Sec)*time.Second + time.Duration(ts.Nsec), err
}
