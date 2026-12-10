package executor

import (
	"errors"
	"fmt"
	"os"
)

// VerifyTeardown checks that a workspace directory has been fully removed.
// Returns nil if the directory does not exist (successful teardown).
func VerifyTeardown(workspaceDir string) error {
	if workspaceDir == "" {
		return errors.New("workspace directory path is empty")
	}
	_, err := os.Stat(workspaceDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat workspace dir: %w", err)
	}
	return fmt.Errorf("workspace directory still exists: %s", workspaceDir)
}
