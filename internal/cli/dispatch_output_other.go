//go:build !darwin && !linux

package cli

import (
	"io"
	"os"
)

// Unsupported process-group platforms refuse execution at the shared seam.
func dispatchFileWriter(file *os.File) (io.Writer, func() error, error) {
	return file, func() error { return nil }, nil
}
