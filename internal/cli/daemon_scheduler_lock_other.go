//go:build !darwin && !linux

package cli

import (
	"fmt"
	"os"
)

func openSchedulerLockFile(path string) (*os.File, error) {
	return nil, fmt.Errorf("scheduler advisory locking unsupported on this platform: %s", path)
}
func validateSchedulerLockFile(_ *os.File, path string) error {
	return fmt.Errorf("scheduler lock validation unsupported: %s", path)
}
func trySchedulerFileLock(_ *os.File) error {
	return fmt.Errorf("scheduler advisory locking unsupported")
}
func unlockSchedulerFile(_ *os.File) error {
	return fmt.Errorf("scheduler advisory locking unsupported")
}
