package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// --- gitclone provisioner ---

type gitCloneProvisioner struct{}

// VerifiesTeardown opts gitclone into post-Cleanup existence checks.
// Cleanup is responsible for removing the clone directory.
func (p *gitCloneProvisioner) VerifiesTeardown() {}

var _ TeardownVerifier = (*gitCloneProvisioner)(nil)

func (p *gitCloneProvisioner) Provision(ctx context.Context, opts ProvisionOpts) (*Workspace, error) {
	if err := validateTaskID(opts.TaskID); err != nil {
		return nil, err
	}
	if opts.RepoURL == "" {
		return nil, errors.New("gitclone mode requires RepoURL")
	}
	if err := validateGitArg("RepoURL", opts.RepoURL); err != nil {
		return nil, err
	}
	if err := validateGitArg("Branch", opts.Branch); err != nil {
		return nil, err
	}

	id, err := generateID()
	if err != nil {
		return nil, fmt.Errorf("generate workspace id: %w", err)
	}

	dir, err := os.MkdirTemp("", fmt.Sprintf("weft-gc-%s-", opts.TaskID))
	if err != nil {
		return nil, fmt.Errorf("create temp directory: %w", err)
	}

	// Shallow clone for speed.
	args := []string{"clone", "--depth=1"}
	if opts.Branch != "" {
		args = append(args, "--branch", opts.Branch)
	}
	args = append(args, "--", opts.RepoURL, dir)

	// Remove the pre-created dir so git clone can create it.
	_ = os.Remove(dir)

	cmd := exec.CommandContext(ctx, "git", args...)

	// Pass credentials via GIT_ASKPASS to avoid exposing tokens in the
	// process list (visible via `ps`). The askpass script reads the token
	// from the child process environment so the token is never written to disk.
	if token := os.Getenv("GIT_TOKEN"); token != "" {
		askpass, cleanup, err := writeAskpassScript()
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("create askpass script: %w", err)
		}
		defer cleanup()
		cmd.Env = append(os.Environ(),
			"GIT_ASKPASS="+askpass,
			"GIT_TERMINAL_PROMPT=0",
			"GIT_TOKEN="+token,
		)
	}

	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("git clone: %w\n%s", err, commandDiagnostic(ctx, string(out)))
	}

	return &Workspace{
		ephemeralRoot: true,
		ID:            id,
		Mode:          ModeGitClone,
		RootDir:       dir,
		TaskID:        opts.TaskID,
		RepoURL:       opts.RepoURL,
	}, nil
}

func (p *gitCloneProvisioner) Cleanup(_ context.Context, ws *Workspace) error {
	if ws == nil || ws.RootDir == "" {
		return nil
	}
	if _, err := os.Stat(ws.RootDir); os.IsNotExist(err) {
		return nil
	}
	return os.RemoveAll(ws.RootDir)
}
