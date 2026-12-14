package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join(wd, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func build(t *testing.T, pkg, out string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = repoRoot(t)
	cmd.Env = os.Environ()
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, combined)
	}
}

func installScript(t *testing.T, src, dst string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, mode); err != nil { //nolint:gosec // G703: dst is a fixture path under this test's t.TempDir(), never external input.
		t.Fatal(err)
	}
	if err := os.Chmod(dst, mode); err != nil {
		t.Fatal(err)
	}
}

func exampleRequest(t *testing.T) []byte {
	t.Helper()
	request := reviewer.Request{
		Version:    1,
		ProjectID:  "project-one",
		ReleaseID:  "release-one",
		BaseRef:    strings.Repeat("1", 40),
		HeadCommit: strings.Repeat("2", 40),
		Root:       t.TempDir(),
		Roster: reviewer.Roster{
			TaskIDs: []string{"task-a"},
			Files:   []reviewer.File{{Path: "a.go", Status: "M", Bytes: 1, SHA256: strings.Repeat("b", 64)}},
		},
		Guidance: "check the boundary",
		Focus:    "all",
		Reviewer: reviewer.Reviewer{
			ID: "codex", TrustKind: "external",
			Owner:          reviewer.Provider{PluginID: "weft-local", DiscoverySource: "bundled", Component: "code"},
			Provider:       reviewer.Provider{PluginID: "command-reviewer", DiscoverySource: "user", Component: "command_review"},
			AdapterVersion: "1",
			ConfigSHA256:   strings.Repeat("a", 64),
			ReviewerID:     "codex-reviewer",
			Model:          "review-model",
		},
		PolicySHA256: strings.Repeat("c", 64),
	}
	inputID, err := request.Digest()
	if err != nil {
		t.Fatal(err)
	}
	request.InputID = inputID
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestOnceEndToEndWithFakeCLI(t *testing.T) {
	example := filepath.Join(t.TempDir(), "command_review")
	fake := filepath.Join(t.TempDir(), "fake-cli")
	build(t, "./examples/command-reviewer", example)
	build(t, "./examples/command-reviewer/testdata/fake-cli", fake)

	root := t.TempDir()
	script := filepath.Join(root, "codex-review")
	installScript(t, filepath.Join(repoRoot(t), "examples", "command-reviewer", "codex-review"), script, 0o700)
	count := filepath.Join(root, "count")
	request := exampleRequest(t)

	cmd := exec.Command(example, "--once", "--script", "codex-review", "--")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "WEFT_GATE_SCRIPT_ROOT="+root, "COMMAND_REVIEWER_CLI="+fake, "COMMAND_REVIEWER_COUNT="+count)
	cmd.Stdin = bytes.NewReader(request)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("example --once: %v\nstderr: %s", err, stderr.String())
	}
	q, err := reviewer.DecodeRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	out := reviewer.DecodeOutcome(q, reviewer.Success, stdout.Bytes())
	if out.Verdict == nil || out.Verdict.Disposition != reviewer.Approved {
		t.Fatalf("outcome = %+v (stdout %q, stderr %q)", out, stdout.String(), stderr.String())
	}
	invocations := 0
	if data, err := os.ReadFile(count); err == nil {
		invocations = strings.Count(string(data), "\n")
	}
	if invocations != 1 {
		t.Fatalf("fake CLI invocations = %d, want 1", invocations)
	}
}

func TestOnceRefusesMissingScript(t *testing.T) {
	example := filepath.Join(t.TempDir(), "command_review")
	build(t, "./examples/command-reviewer", example)
	root := t.TempDir()
	cmd := exec.Command(example, "--once", "--script", "missing", "--")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "WEFT_GATE_SCRIPT_ROOT="+root)
	cmd.Stdin = bytes.NewReader(exampleRequest(t))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Fatalf("missing script accepted: %s", stderr.String())
	}
}
