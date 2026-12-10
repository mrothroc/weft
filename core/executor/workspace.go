package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
)

// safeTaskIDPattern matches TaskIDs containing only safe characters.
var safeTaskIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// validateTaskID checks that a TaskID is safe for use in file paths.
// Rejects path traversal characters (.., /, \) and other dangerous input.
func validateTaskID(taskID string) error {
	if taskID == "" {
		return nil // empty is allowed (MkdirTemp pattern just omits it)
	}
	if !safeTaskIDPattern.MatchString(taskID) {
		return fmt.Errorf("invalid TaskID %q: must contain only alphanumeric, hyphens, underscores", taskID)
	}
	return nil
}

// WorkspaceMode defines how a workspace is provisioned.
type WorkspaceMode string

const (
	// ModeTmpdir provisions a temporary directory. Suitable for testing.
	ModeTmpdir WorkspaceMode = "tmpdir"
	// ModeWorktree provisions a git worktree. Faster startup, weaker isolation.
	ModeWorktree WorkspaceMode = "worktree"
	// ModeContainer provisions an ephemeral Docker container per task. Strongest isolation.
	ModeContainer WorkspaceMode = "container"
	// ModeGitClone provisions a workspace by shallow-cloning a remote repo.
	// Supports private repos via GIT_TOKEN env var. For workers that fetch
	// their own source instead of inheriting a checked-out tree.
	ModeGitClone WorkspaceMode = "gitclone"
	// ModeTarball provisions a workspace by downloading and extracting a
	// tarball from a URL. The URL is passed via ProvisionOpts.WorkspaceURI.
	// For workers receiving workspaces from enqueue clients.
	ModeTarball WorkspaceMode = "tarball"
)

// Provisioner manages workspace lifecycle: creation and teardown.
type Provisioner interface {
	Provision(ctx context.Context, opts ProvisionOpts) (*Workspace, error)
	Cleanup(ctx context.Context, ws *Workspace) error
}

// TeardownVerifier is implemented by a Provisioner whose Cleanup is
// responsible for removing the workspace root. RunnerRuntime calls
// VerifyTeardown only when the active provisioner implements it.
//
// A provisioner that does not implement TeardownVerifier is declaring
// that its root is not meant to be removed. Absence means do not verify:
// the dangerous failure is a false teardown warning on every persistent
// run, not a missing warning on an unknown provisioner.
type TeardownVerifier interface {
	VerifiesTeardown()
}

// ProvisionOpts configures workspace provisioning.
type ProvisionOpts struct {
	RunID           string        // opaque admitted run label; never a path allocator
	Lease           LeaseRef      // captured acquisition; empty for explicit unbound provisioners
	Mode            WorkspaceMode // provisioning strategy
	RepoURL         string        // git repo to clone (optional)
	Branch          string        // branch to checkout (optional)
	TaskID          string        // for labeling the workspace
	WorkspaceURI    string        // URL to download workspace tarball (for ModeTarball)
	WorkspaceSHA256 string        // SHA256 checksum for tarball integrity verification
	PatchURI        string        // URL to download a unified diff patch to apply after provisioning
	PatchSHA256     string        // SHA256 checksum for patch integrity verification
	// Run and FleetGit are the admitted acquisition and its Git endpoints. Only
	// a fleet provisioner reads them, and it refuses a provision without both.
	Run      RunBinding
	FleetGit *FleetGitDescriptor
}

// Workspace represents a provisioned execution environment.
type Workspace struct {
	ephemeralRoot bool // private allocation witness; never evidence or wire authority
	tmpdir        *tmpdirAllocation

	RunID string // opaque admitted run label
	// ManagedIdentity is acquisition evidence, never a wire result or authority to execute.
	ManagedIdentity *ManagedWorkspaceIdentity `json:"-"`
	ID              string                    // unique workspace identifier
	Mode            WorkspaceMode             // how it was provisioned
	RootDir         string                    // absolute path to workspace root
	TaskID          string                    // task this workspace belongs to
	RepoURL         string                    // original repo URL (for worktree cleanup)
	Metadata        map[string]any            // extensible metadata for plugins
}

// NewProvisioner returns a Provisioner for the given mode.
func NewProvisioner(mode WorkspaceMode) (Provisioner, error) {
	switch mode {
	case ModeTmpdir:
		return NewTmpdirProvisioner(), nil
	case ModeWorktree:
		return &worktreeProvisioner{}, nil
	case ModeContainer:
		return &containerProvisioner{}, nil
	case ModeGitClone:
		return &gitCloneProvisioner{}, nil
	case ModeTarball:
		return NewTarballProvisioner(DefaultSecurityPolicy()), nil
	default:
		return nil, fmt.Errorf("unknown workspace mode: %q", mode)
	}
}

func generateID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
