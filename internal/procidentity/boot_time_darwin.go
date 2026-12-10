//go:build darwin

package procidentity

import (
	"time"

	"golang.org/x/sys/unix"
)

// BootTime is the start of the current boot, from kern.boottime.
func BootTime() (time.Time, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(tv.Unix()).UTC(), nil
}
