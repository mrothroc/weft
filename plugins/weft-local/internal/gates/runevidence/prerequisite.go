package runevidence

import (
	"context"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gitutil"
)

// treeTimeout bounds the interval tree comparison.
const treeTimeout = 30 * time.Second

// Decision distinguishes missing production from malformed declarations.
type Decision struct {
	Managed      bool
	Missing      bool
	Contradicted bool
	NoChange     *Payload
	Malformed    error
	Input        coreworker.WorkflowGateInput
	Dirty        bool
	Unchanged    bool
}

// InvalidError distinguishes malformed input from missing production findings.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return "malformed run evidence: " + e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

// Evaluate is the single prerequisite shared by all three gates and surfaces.
// It consumes host-supplied facts, without guessing a base or inspecting task history.
func Evaluate(ctx context.Context, data any) (decision Decision, err error) {
	defer func() {
		if err != nil {
			err = &InvalidError{Err: err}
		}
	}()
	var input coreworker.WorkflowGateInput
	switch value := data.(type) {
	case coreworker.WorkflowGateInput:
		input = value
	case *coreworker.WorkflowGateInput:
		if value == nil {
			return Decision{}, fmt.Errorf("nil gate input")
		}
		input = *value
	case nil, string: // Existing standalone local/root-only calls.
	default:
		// Legacy opaque local inputs have no acquisition facts. Protocol inputs are
		// decoded strictly before this path; known managed producers always use the envelope.
		return Decision{}, nil
	}
	d := Decision{Managed: input.WorkspaceManaged, Input: input}
	if !d.Managed {
		if input.WorkspaceSnapshot != nil {
			return d, fmt.Errorf("snapshot requires workspace_managed=true")
		}
		return d, nil
	}
	snapshot := input.WorkspaceSnapshot
	if snapshot == nil || !snapshot.Managed {
		return d, fmt.Errorf("managed gate input requires managed workspace_snapshot")
	}
	ref := snapshot.ResultRef
	if !filepath.IsAbs(ref.RepositoryCommonDir) || !strings.HasPrefix(ref.Branch, "refs/heads/weft/lease/") || !objectID(ref.BaseCommit) || !objectID(ref.HeadCommit) {
		return d, fmt.Errorf("invalid managed workspace snapshot reference")
	}
	d.Dirty = snapshot.Dirty
	d.Unchanged = ref.BaseCommit == ref.HeadCommit
	if !d.Unchanged {
		trees, err := compareTrees(ctx, ref.RepositoryCommonDir, "rev-parse", ref.BaseCommit+"^{tree}", ref.HeadCommit+"^{tree}")
		if err != nil {
			return d, err
		}
		lines := strings.Split(strings.TrimRight(trees, "\n"), "\n")
		if len(lines) != 2 {
			return d, fmt.Errorf("tree comparison returned %d lines", len(lines))
		}
		d.Unchanged = lines[0] == lines[1]
	}
	p, declared, parseErr := parseArtifact(input.Artifact)
	if parseErr != nil {
		if d.Unchanged || !declared {
			return d, parseErr
		}
		// The work is already committed; return the malformed optional block
		// as a correctable completion-evidence finding instead of discarding it.
		d.Malformed = parseErr
		d.Missing = snapshot.Dirty
		d.Contradicted = true
		return d, nil
	}
	d.NoChange = p
	d.Missing = snapshot.Dirty || (d.Unchanged && p == nil)
	d.Contradicted = !d.Unchanged && p != nil
	return d, nil
}
func objectID(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && (len(b) == 20 || len(b) == 32) && s == strings.ToLower(s)
}
func MissingViolation(d Decision) gate.Violation {
	message := "managed run produced no commits: commit changes locally, or supply the no-change block"
	switch {
	case d.Dirty:
		message = "managed run has uncommitted changes: commit changes locally before gate evaluation"
	case d.Contradicted:
		if d.Malformed != nil {
			message = fmt.Sprintf("managed run committed changes but also printed a malformed no-change block: %s; remove the <weft-no-change> block when the task's files changed", d.Malformed)
		} else {
			message = "managed run committed changes but also printed a no-change block: remove the <weft-no-change> block when the task's files changed"
		}
	}
	return gate.Violation{
		Type: "completion_evidence", Severity: "HIGH", Description: message,
	}
}

// LabelStandalone runs after ordinary verdict calculation so INFO cannot approve it.
func LabelStandalone(result *gate.GateResult, d Decision) {
	if d.Managed {
		return
	}
	if len(result.Annotations) > 0 {
		for len(result.Annotations) < len(result.Violations) {
			result.Annotations = append(result.Annotations, nil)
		}
		result.Annotations = append(result.Annotations, nil)
	}
	result.Violations = append(result.Violations, gate.Violation{
		Type: "standalone_check_verdict", Severity: "INFO", Description: gatecatalog.StandaloneVerdictLabel,
	})
}

func compareTrees(ctx context.Context, root string, args ...string) (string, error) {
	if !execproc.HasProcessEvidenceCollector(ctx) {
		return gitutil.RunGit(ctx, root, treeTimeout, args...)
	}
	r := execproc.Run(ctx, execproc.Spec{Binary: "git", Args: args, Dir: root, Timeout: treeTimeout, WaitDelay: execproc.CLIWaitDelay})
	if r.Err != nil {
		return "", r.Err
	}
	if r.StdoutTruncated {
		return "", fmt.Errorf("truncated tree comparison")
	}
	return r.Stdout, nil
}
