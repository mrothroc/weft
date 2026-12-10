//go:build !linux && !darwin

package worker

import (
	"errors"
	"time"
)

func fleetElapsedTime() (time.Duration, error) {
	return 0, errors.ErrUnsupported
}
