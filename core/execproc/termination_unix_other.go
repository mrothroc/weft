//go:build unix && !darwin && !linux

package execproc

import "errors"

func engineTerminationSupported() bool { return false }

func childExitReady(int) (bool, error) {
	return false, errors.New("non-reaping child readiness is unsupported")
}
