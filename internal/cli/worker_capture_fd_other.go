//go:build !darwin && !linux

package cli

import (
	"fmt"
	"os"
)

func duplicateCaptureFile(*os.File) (*os.File, error) {
	return nil, fmt.Errorf("headless capture unsupported")
}
func consumeCaptureFile(int, bool) (*os.File, error) {
	return nil, fmt.Errorf("headless capture unsupported")
}
func writeStartupDecision(*os.File, []byte) error { return fmt.Errorf("headless startup unsupported") }
