package gatecontract_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

const verificationWorkflow = `process: {name: fixture}
initial: ready
states:
  - {name: ready}
  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: ready, to: [done]}
`

func TestVerificationManagedCommandSourceUsesCandidate(t *testing.T) {
	root := t.TempDir()
	candidate := filepath.Join(t.TempDir(), "candidate")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(dir string) string {
		t.Helper()
		git(dir, "add", "--", ".weft/process.yaml", "check")
		git(dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "command policy")
		return git(dir, "rev-parse", "HEAD")
	}
	git(root, "init", "-q")
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "observed")
	write(filepath.Join(root, "check"), fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$1\" > %q\npwd -P >> %q\n", marker, marker), 0700)
	write(filepath.Join(root, ".weft", "process.yaml"), verificationWorkflow+"verification: {commands: [[./check, base]]}\n", 0600)
	base := commit(root)
	git(root, "worktree", "add", "--detach", candidate, base)
	var input worker.WorkflowGateInput
	if err := json.Unmarshal([]byte(`{"workspace_managed":true,"workspace_snapshot":{"managed":true,"dirty":false,"result_ref":{"branch":"refs/heads/weft/lease/fixture"}}}`), &input); err != nil {
		t.Fatal(err)
	}
	input.Root = candidate
	ref := &input.WorkspaceSnapshot.ResultRef
	ref.RepositoryCommonDir = git(root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	ref.BaseCommit = base
	// Production always hands the plugin a captured runtime layout; without it
	// the managed verification cache provider cannot resolve a private root.
	pool := t.TempDir()
	if err := os.Chmod(pool, 0700); err != nil {
		t.Fatal(err)
	}
	runtimeInputs := runtimepath.Inputs{RuntimeDir: pool, Home: t.TempDir()}
	evaluate := func(head string) (bool, bool) {
		t.Helper()
		ref.HeadCommit = head
		evidence, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		request, err := json.Marshal(map[string]string{"gate_name": "verification", "evidence_json": string(evidence)})
		if err != nil {
			t.Fatal(err)
		}
		response := servertest.StdioRoundtrip(t, servertest.NewServer(t, root, weftlocal.WithRuntimeInputs(runtimeInputs)), "gates", "evaluate", request)
		servertest.AssertNoProtocolError(t, response)
		decoded, err := plugin.DecodeGateResult("verification", "gates", response.Result)
		if err != nil {
			t.Fatal(err)
		}
		var marker struct {
			NotApplicable bool `json:"not_applicable"`
		}
		if err := json.Unmarshal(response.Result, &marker); err != nil {
			t.Fatal(err)
		}
		return decoded.Passed, marker.NotApplicable
	}
	file := filepath.Join(candidate, ".weft", "process.yaml")
	write(file, verificationWorkflow+"verification: {commands: [[./check, candidate]]}\n", 0600)
	if passed, skipped := evaluate(commit(candidate)); !passed || skipped {
		t.Errorf("candidate command did not pass: passed=%v skipped=%v", passed, skipped)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(marker)
	if err != nil || string(got) != "candidate\n"+resolved+"\n" {
		t.Errorf("expected candidate command from workspace: %q, %v", got, err)
	}
	write(file, verificationWorkflow, 0600)
	if passed, skipped := evaluate(commit(candidate)); passed || !skipped {
		t.Errorf("removing the candidate command must be not applicable: passed=%v skipped=%v", passed, skipped)
	}
}
