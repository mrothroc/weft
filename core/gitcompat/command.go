package gitcompat

import (
	"context"
	"os/exec"
	"path/filepath"
)

// CheckCommand checks the binary already selected by exec.Command, leaving
// LookPath errors (including ErrDot) for its operational call to return. It pins
// the same absolute path for Run when lookup succeeded.
// Set Dir and Env before calling. No operational arguments are run on refusal.
func CheckCommand(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if cmd.Err != nil {
		return nil
	}
	path, err := filepath.Abs(cmd.Path)
	if err != nil {
		return ctx.Err()
	}
	cmd.Path = path
	return Check(ctx, path, cmd.Dir, cmd.Env)
}
