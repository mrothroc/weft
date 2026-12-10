//go:build linux

package procidentity

import "time"

// BootTime is the start of the current boot, from /proc/stat btime.
func BootTime() (time.Time, error) {
	seconds, err := linuxBootTimeSeconds()
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, 0).UTC(), nil
}
