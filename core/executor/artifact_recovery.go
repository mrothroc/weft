package executor

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/process"
)

const MaxArtifactRecoveryBytes = 64 * 1024
const artifactRecoveryFooter = "\nWEFT_ARTIFACT_RECOVERY_V1:"

// ArtifactRecovery names unvalidated local material, never published output.
// Command vectors preserve exact arguments without shell interpolation.
type ArtifactRecovery struct {
	Version        int                      `json:"version"`
	RunID          string                   `json:"run_id"`
	Stage          string                   `json:"stage"`
	Visit          uint64                   `json:"visit"`
	WorkspaceID    string                   `json:"workspace_id"`
	WorkspaceRoot  string                   `json:"workspace_root"`
	Disposition    string                   `json:"disposition"`
	Validation     string                   `json:"validation"`
	Outputs        []ArtifactRecoveryOutput `json:"outputs"`
	RecordDigest   string                   `json:"record_digest,omitempty"`
	ListCommand    []string                 `json:"list_command,omitempty"`
	ReclaimCommand []string                 `json:"reclaim_command,omitempty"`
}

type ArtifactRecoveryOutput struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Observation string `json:"observation"`
}

// ManagedWorktreeRecordDigest is a public fingerprint, not deletion authority.
// Include all versioned fields so renewal or disposition changes invalidate it.
func ManagedWorktreeRecordDigest(record WorktreeRecord) string {
	raw, err := json.Marshal(record)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (r *ArtifactRecovery) commands(record WorktreeRecord) {
	r.RecordDigest = ManagedWorktreeRecordDigest(record)
	r.ListCommand = []string{"weft", "workspace", "recovery-list", "--root", record.SourceRoot}
	r.ReclaimCommand = []string{"weft", "workspace", "recovery-reclaim", record.WorkspaceID, "--root", record.SourceRoot, "--expected-record", r.RecordDigest, "--discard"}
}

func (r *ArtifactRecovery) encoded() ([]byte, error) {
	if r == nil || r.Version != 1 || r.RunID == "" || r.Stage == "" || r.Visit == 0 || !filepath.IsAbs(r.WorkspaceRoot) || r.Disposition != WorktreeRecoveryUnsettled || r.Validation != "unvalidated" || len(r.Outputs) == 0 || len(r.Outputs) > process.MaxOutputArtifacts {
		return nil, ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	}
	seen := make(map[string]bool)
	for _, out := range r.Outputs {
		if out.Name == "" || seen[out.Name] || process.ValidateArtifactPath(out.Path) != nil {
			return nil, ArtifactFailure("ARTIFACT_DECLARATION_INVALID", nil)
		}
		seen[out.Name] = true
		switch out.Observation {
		case "present", "absent", "unsafe", "unknown":
		default:
			return nil, ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxArtifactRecoveryBytes {
		return nil, ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	return raw, nil
}

// AppendArtifactRecovery uses a final LF/footer/byte-count frame. The JSON is
// exactly N bytes BEFORE the footer; the original reason is never searched or
// escaped. See stage-artifact-hooks.md for the versioned wire grammar.
func AppendArtifactRecovery(reason string, r *ArtifactRecovery) (string, error) {
	raw, err := r.encoded()
	if err != nil {
		return "", err
	}
	return reason + "\n" + string(raw) + artifactRecoveryFooter + strconv.Itoa(len(raw)) + "\n", nil
}

func ParseArtifactRecovery(reason string) (string, *ArtifactRecovery, error) {
	bad := errors.New("artifact recovery frame invalid")
	if !strings.HasSuffix(reason, "\n") {
		return reason, nil, bad
	}
	end := len(reason) - 1
	footer := strings.LastIndex(reason[:end], artifactRecoveryFooter)
	if footer < 0 {
		return reason, nil, bad
	}
	digits := reason[footer+len(artifactRecoveryFooter) : end]
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || n > MaxArtifactRecoveryBytes || strconv.Itoa(n) != digits {
		return reason, nil, bad
	}
	start := footer - n
	if start <= 0 || reason[start-1] != '\n' {
		return reason, nil, bad
	}
	var r ArtifactRecovery
	if err := jsonstrict.Decode([]byte(reason[start:footer]), &r, jsonstrict.WithMaxBytes(MaxArtifactRecoveryBytes)); err != nil {
		return reason, nil, bad
	}
	if _, err := r.encoded(); err != nil {
		return reason, nil, err
	}
	return reason[:start-1], &r, nil
}

// ArtifactRecoveryFromTerminal is historical readback, never effect authority.
func ArtifactRecoveryFromTerminal(p TerminalPayload) *ArtifactRecovery {
	if p.Kind == TerminalReportFail {
		_, r, _ := ParseArtifactRecovery(p.Reason)
		return r
	}
	if p.Kind == TerminalReportEscalate {
		raw := p.Event.Metadata["artifact_recovery"]
		if len(raw) > MaxArtifactRecoveryBytes {
			return nil
		}
		var r ArtifactRecovery
		if jsonstrict.Decode([]byte(raw), &r, jsonstrict.WithMaxBytes(MaxArtifactRecoveryBytes)) == nil {
			if _, err := r.encoded(); err == nil {
				return &r
			}
		}
	}
	return nil
}
