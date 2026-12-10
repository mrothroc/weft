package executor

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
)

// DehydrationPayload captures all state needed to resume a suspended worker
// task. The workspace patch is the git diff of uncommitted changes;
// the remaining fields provide engine and process context for rehydration.
type DehydrationPayload struct {
	// WorkspacePatch is the output of `git diff --binary HEAD` capturing all
	// uncommitted workspace changes. May be empty if no files were modified.
	WorkspacePatch []byte `json:"workspace_patch"`

	// PatchFormat describes the patch encoding. Currently always
	// "git-diff-unified" but extensible for future formats (e.g., compressed).
	PatchFormat string `json:"patch_format"`

	// ProcessState is the workflow state at dehydration (e.g., "waiting_for_human").
	ProcessState string `json:"process_state"`

	// Model is the engine model name used during execution.
	Model string `json:"model,omitempty"`

	// RevisionCount is the number of revision cycles completed before suspension.
	RevisionCount int `json:"revision_count"`

	// GateHistory contains all gate evaluation attempts from the execution.
	GateHistory []GateAttempt `json:"gate_history,omitempty"`

	// ImageDigest is the container image SHA256 digest for pinned resume.
	// Format: "sha256:<hex>".
	ImageDigest string `json:"image_digest,omitempty"`

	// EngineMetadata carries extensible engine-specific context.
	EngineMetadata map[string]string `json:"engine_metadata,omitempty"`
}

// DehydrationContext provides the non-workspace data needed to build a
// DehydrationPayload. The Dehydrator combines this with workspace state
// (git diff) to produce the full payload.
type DehydrationContext struct {
	ProcessState  string
	Model         string
	RevisionCount int
	GateHistory   []GateAttempt
	ImageDigest   string
}

// Dehydrator captures workspace state for persistence before a worker exits.
// Implementations produce a DehydrationPayload containing the workspace
// diff and execution context. The WorkflowRunner calls Dehydrate() when
// entering waiting_for_human and includes the result in the EscalationEvent.
//
// Workers backed by a persistent filesystem do not set a Dehydrator (nil
// check skips dehydration).
type Dehydrator interface {
	Dehydrate(ctx context.Context, workspace *Workspace, state DehydrationContext) (*DehydrationPayload, error)
}

// PatchFormatGitDiffUnified is the patch format identifier for standard
// git unified diff output (including --binary for binary file support).
const PatchFormatGitDiffUnified = "git-diff-unified"

// GitDehydrator implements Dehydrator by running `git diff --binary HEAD`
// in the workspace to capture all uncommitted changes.
type GitDehydrator struct{}

// NewGitDehydrator creates a GitDehydrator.
func NewGitDehydrator() *GitDehydrator {
	return &GitDehydrator{}
}

// Dehydrate captures the workspace diff and assembles a DehydrationPayload.
// Returns an error if the workspace is not a git repository or if git diff fails.
func (d *GitDehydrator) Dehydrate(ctx context.Context, workspace *Workspace, state DehydrationContext) (*DehydrationPayload, error) {
	if workspace == nil {
		return nil, fmt.Errorf("dehydrate: workspace is nil")
	}

	patch, err := gitDiff(ctx, workspace.RootDir)
	if err != nil {
		return nil, fmt.Errorf("dehydrate: git diff in %s: %w", workspace.RootDir, err)
	}

	return &DehydrationPayload{
		WorkspacePatch: patch,
		PatchFormat:    PatchFormatGitDiffUnified,
		ProcessState:   state.ProcessState,
		Model:          state.Model,
		RevisionCount:  state.RevisionCount,
		GateHistory:    state.GateHistory,
		ImageDigest:    state.ImageDigest,
	}, nil
}

// gitDiff runs `git diff --binary HEAD` in the given directory and returns
// the output. It first runs `git add --intent-to-add .` so that untracked
// files appear in the diff (intent-to-add marks them as empty new files in
// the index without staging their content). Returns an error if either
// command fails.
func gitDiff(ctx context.Context, dir string) ([]byte, error) {
	// Stage untracked files with --intent-to-add so they appear in the
	// diff output. Without this, `git diff --binary HEAD` only captures
	// changes to tracked files, silently dropping any new files created
	// during execution.
	addCmd := exec.CommandContext(ctx, "git", "add", "--intent-to-add", ".")
	addCmd.Dir = dir
	var addStderr bytes.Buffer
	addCmd.Stderr = &addStderr
	if err := addCmd.Run(); err != nil {
		return nil, fmt.Errorf("git add --intent-to-add failed: %w (stderr: %s)", err, addStderr.String())
	}

	cmd := exec.CommandContext(ctx, "git", "diff", "--binary", "HEAD")
	cmd.Dir = dir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git diff failed: %w (stderr: %s)", err, stderr.String())
	}

	return stdout.Bytes(), nil
}

// ImageDigestFromEnv reads the container image digest from the IMAGE_DIGEST
// environment variable. Returns empty string when the variable is unset.
//
// Provider-specific fallback variables must be handled by the provider
// adapter before calling into core. Core is provider-neutral and must not
// reference provider-specific env vocabulary.
func ImageDigestFromEnv() string {
	return os.Getenv("IMAGE_DIGEST")
}
