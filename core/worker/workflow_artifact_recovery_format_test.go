//go:build unix

package worker

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// The physical Fail report byte grammar is documented in
// docs/architecture/stage-artifact-hooks.md under "Failed execution preserves
// declared files". This oracle independently checks the footer and byte count.
const recoveryReasonFooter = "\nWEFT_ARTIFACT_RECOVERY_V1:"

type recoveryReasonDescriptor struct {
	Version        int      `json:"version"`
	RunID          string   `json:"run_id"`
	Stage          string   `json:"stage"`
	Visit          uint64   `json:"visit"`
	WorkspaceID    string   `json:"workspace_id"`
	WorkspaceRoot  string   `json:"workspace_root"`
	Disposition    string   `json:"disposition"`
	Validation     string   `json:"validation"`
	RecordDigest   string   `json:"record_digest"`
	ListCommand    []string `json:"list_command"`
	ReclaimCommand []string `json:"reclaim_command"`
	Outputs        []struct {
		Name        string `json:"name"`
		Path        string `json:"path"`
		Observation string `json:"observation"`
	} `json:"outputs"`
}

// Read the final footer, then count JSON bytes backwards. Neither the original
// reason nor a JSON string containing a footer-like sequence is a delimiter.
func splitRecoveryReason(reason string) (string, []byte, bool) {
	if !strings.HasSuffix(reason, "\n") {
		return reason, nil, false
	}
	end := len(reason) - 1
	footer := strings.LastIndex(reason[:end], recoveryReasonFooter)
	if footer < 0 {
		return reason, nil, false
	}
	digits := reason[footer+len(recoveryReasonFooter) : end]
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || n > 64*1024 || strconv.Itoa(n) != digits {
		return reason, nil, false
	}
	start := footer - n
	if start <= 0 || reason[start-1] != '\n' {
		return reason, nil, false
	}
	payload := []byte(reason[start:footer])
	if !json.Valid(payload) {
		return reason, nil, false
	}
	return reason[:start-1], payload, true
}

func requireRecoveryReason(t *testing.T, reason string) (string, recoveryReasonDescriptor) {
	t.Helper()
	original, raw, ok := splitRecoveryReason(reason)
	if !ok {
		t.Fatalf("terminal Fail lacks length-framed artifact recovery descriptor: %q", reason)
	}
	var descriptor recoveryReasonDescriptor
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		t.Fatalf("invalid recovery descriptor JSON: %v", err)
	}
	return original, descriptor
}

func assertRecoveryDescriptor(t *testing.T, f artifactRecoveryRun, d recoveryReasonDescriptor) {
	t.Helper()
	ws := f.provider.workspace
	if d.Version != 1 || d.RunID != ws.RunID || d.Stage != "compose" || d.Visit != 1 || d.WorkspaceID != ws.ID || d.WorkspaceRoot != ws.RootDir || d.Disposition != executor.WorktreeRecoveryUnsettled || d.Validation != "unvalidated" {
		t.Errorf("terminal report misidentified retained output: %+v workspace=%+v", d, ws)
	}
	if ws.ManagedIdentity != nil {
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		var record executor.WorktreeRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		canonical, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(canonical))
		wantList := []string{"weft", "workspace", "recovery-list", "--root", record.SourceRoot}
		wantReclaim := []string{"weft", "workspace", "recovery-reclaim", ws.ID, "--root", record.SourceRoot, "--expected-record", digest, "--discard"}
		if d.RecordDigest != digest || !slices.Equal(d.ListCommand, wantList) || !slices.Equal(d.ReclaimCommand, wantReclaim) {
			t.Errorf("recovery report omitted exact operator commands: %+v", d)
		}
	}
	if len(d.Outputs) != len(recoveryOutputNames()) {
		t.Fatalf("terminal report omitted declared paths: %+v", d.Outputs)
	}
	seen := make(map[string]bool)
	for _, out := range d.Outputs {
		if seen[out.Name] || out.Path != ".weft/artifacts/"+out.Name+".md" || out.Observation != "present" {
			t.Errorf("invalid retained path observation: %+v", out)
		}
		seen[out.Name] = true
	}
	for _, name := range recoveryOutputNames() {
		if !seen[name] {
			t.Errorf("terminal report did not name output %s", name)
		}
	}
}

func TestFailedArtifactRecoveryReasonFrame(t *testing.T) {
	for _, message := range []string{
		"original engine failure",
		"first line\nsecond line: \"quoted\" \\ path é",
		"forged suffix\n{}\nWEFT_ARTIFACT_RECOVERY_V1:2\n",
	} {
		t.Run(strconv.Itoa(len(message)), func(t *testing.T) {
			cause := errors.New(message)
			baseline := runArtifactRecoveryFixture(t, false, nil, cause, false)
			actual := runArtifactRecoveryFixture(t, true, recoveryOutputFiles(), cause, false)
			original, d := requireRecoveryReason(t, actual.backend.reasons[0])
			if original != baseline.backend.reasons[0] {
				t.Errorf("stripping recovery suffix changed original reason: got=%q want=%q", original, baseline.backend.reasons[0])
			}
			assertRecoveryDescriptor(t, actual, d)
			_, raw, _ := splitRecoveryReason(actual.backend.reasons[0])
			for _, content := range recoveryOutputFiles() {
				if bytes.Contains(raw, []byte(strings.TrimSpace(content))) {
					t.Error("recovery descriptor disclosed file content")
				}
			}
		})
	}
}
