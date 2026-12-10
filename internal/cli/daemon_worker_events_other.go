//go:build !darwin && !linux

package cli

import "io"

// Optional presentation is disabled where a nonblocking owned writer is absent.
func workerEventWriter(io.Writer) (func([]byte) (int, error), func() error) {
	return nil, nil
}
