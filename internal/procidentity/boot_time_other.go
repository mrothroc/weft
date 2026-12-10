//go:build !darwin && !linux

package procidentity

import (
	"errors"
	"time"
)

// BootTime is unavailable on this platform.
func BootTime() (time.Time, error) {
	return time.Time{}, errors.New("procidentity: boot time unavailable on this platform")
}
