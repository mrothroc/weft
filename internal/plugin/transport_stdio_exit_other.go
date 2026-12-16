//go:build !darwin && !linux

package plugin

import "errors"

// pluginProcessExited is unavailable where non-reaping child readiness is
// unsupported; the reaper falls back to waiting for the stderr drain.
func pluginProcessExited(int) (bool, error) {
	return false, errors.New("non-reaping child readiness is unsupported")
}
