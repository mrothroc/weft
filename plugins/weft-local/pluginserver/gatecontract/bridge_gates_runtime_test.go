package gatecontract_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// gateEvaluateParamsJSON builds a gates.evaluate request whose evidence_json is
// a double-encoded WorkflowGateInput STRING (the shape the protocol expects).
func gateEvaluateParamsJSON(t *testing.T, gateName, root, ac string) json.RawMessage {
	t.Helper()
	inner, err := json.Marshal(map[string]string{
		"root":       root,
		"acceptance": ac,
	})
	if err != nil {
		t.Fatalf("marshal gate input: %v", err)
	}
	params, err := json.Marshal(map[string]string{
		"gate_name":     gateName,
		"evidence_json": string(inner),
	})
	if err != nil {
		t.Fatalf("marshal gate params: %v", err)
	}
	return params
}

// TestGatesEvaluate_Verification_Pass asserts the "verification" gate is wired
// into gates.evaluate and passes on a buildable Go module.
func TestGatesEvaluate_Verification_Pass(t *testing.T) {
	root := t.TempDir()
	writeBuildableGoModule(t, root)

	server := servertest.NewServer(t, root)
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate",
		gateEvaluateParamsJSON(t, "verification", root, ""))
	servertest.AssertNoProtocolError(t, resp)
	result := decodeGateEvaluateResult(t, resp)
	if result.GateName != "verification" {
		t.Fatalf("GateName = %q, want verification", result.GateName)
	}
	if !result.Passed {
		t.Fatalf("verification on a buildable module = not passed; violations: %+v", result.Violations)
	}
}

// TestGatesEvaluate_AcceptanceCheck_RejectsEmptyDiff asserts the
// "acceptance_check" gate is wired into gates.evaluate and rejects a workspace
// with no changes (empty diff against a git repo with one commit).
func TestGatesEvaluate_AcceptanceCheck_RejectsEmptyDiff(t *testing.T) {
	// The gate evaluates the `root` carried in the evidence, which is a
	// distinct clean git repo (empty diff). The plugin server's own root is a
	// separate temp dir so the plugin DB file is not seen as an untracked
	// change in the evaluated workspace.
	workspace := t.TempDir()
	initGitRepoWithCommit(t, workspace)

	server := servertest.NewServer(t, t.TempDir())
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate",
		gateEvaluateParamsJSON(t, "acceptance_check", workspace, "The CLI must export CSV"))
	servertest.AssertNoProtocolError(t, resp)
	result := decodeGateEvaluateResult(t, resp)
	if result.GateName != "acceptance_check" {
		t.Fatalf("GateName = %q, want acceptance_check", result.GateName)
	}
	if result.Passed {
		t.Fatalf("acceptance_check on an empty diff = passed; want rejected with a blocking violation")
	}
	if len(result.Violations) == 0 {
		t.Fatalf("acceptance_check rejection carried no violations")
	}
}

// TestGatesEvaluate_AcceptanceCheck_Type asserts the runtime gate adapter
// reports a deterministic type (no stochastic verifier is wired into the
// protocol path).
func TestGatesEvaluate_AcceptanceCheck_Type(t *testing.T) {
	workspace := t.TempDir()
	initGitRepoWithCommit(t, workspace)
	server := servertest.NewServer(t, t.TempDir())
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate",
		gateEvaluateParamsJSON(t, "acceptance_check", workspace, ""))
	servertest.AssertNoProtocolError(t, resp)
	result := decodeGateEvaluateResult(t, resp)
	if result.GateType != "deterministic" {
		t.Fatalf("acceptance_check gate_type = %q, want deterministic", result.GateType)
	}
}

func writeBuildableGoModule(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module verifytest\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
}

func initGitRepoWithCommit(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	run("add", ".")
	run("commit", "-m", "seed")
}
