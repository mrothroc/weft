package gateevidence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func seedDocsWorkspace(t *testing.T, root string, current bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "--", "currency.md"}} {
		if args[0] == "add" {
			body := "stale"
			if current {
				body = "current"
			}
			if err := os.WriteFile(filepath.Join(root, "currency.md"), []byte("<!-- weft:generated id=currency -->\n"+body+"\n<!-- /weft:generated id=currency -->\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %v %s", err, out)
		}
	}
	generator := docregionstest.WriteGenerator(t, root, "generate.sh", "#!/bin/sh\npwd > generator-root\nprintf 'current\\n'\n")
	registry := fmt.Sprintf("version: 1\ngenerators:\n  currency: {command: [%q], description: fixture, target: currency.md, timeout: 5s}\n", generator)
	if err := os.WriteFile(filepath.Join(root, ".weft", "doc-generators.yaml"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDocsCurrentUsesEvidenceWorkspace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, workspaceCurrent := range []bool{true, false} {
		t.Run(fmt.Sprint(workspaceCurrent), func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "workspace")
			seedDocsWorkspace(t, root, !workspaceCurrent)
			seedDocsWorkspace(t, workspace, workspaceCurrent)
			server := servertest.NewServer(t, root)
			raw, err := json.Marshal(coreworker.WorkflowGateInput{Root: workspace, TaskID: "task", Title: "title", Description: "description", Acceptance: "acceptance"})
			if err != nil {
				t.Fatal(err)
			}
			params, err := json.Marshal(map[string]any{"gate_name": "docs_current", "evidence_json": string(raw)})
			if err != nil {
				t.Fatal(err)
			}
			resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", params)
			servertest.AssertNoProtocolError(t, resp)
			var result struct {
				Passed     bool `json:"passed"`
				Violations []struct {
					Type        string `json:"type"`
					Severity    string `json:"severity"`
					Description string `json:"description"`
				} `json:"violations"`
			}
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				t.Fatal(err)
			}
			if result.Passed != workspaceCurrent {
				t.Fatalf("workspace current=%v, result=%s", workspaceCurrent, resp.Result)
			}
			if !workspaceCurrent && (len(result.Violations) != 2 || result.Violations[0].Type != "stale_region") {
				t.Fatalf("want stale workspace finding: %s", resp.Result)
			}
			label := result.Violations[len(result.Violations)-1]
			if label.Type != "standalone_check_verdict" || label.Severity != "INFO" || label.Description != "standalone check verdict, not evidence of work" {
				t.Fatalf("standalone label: %+v", label)
			}
			observed, err := os.ReadFile(filepath.Join(workspace, "generator-root"))
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := filepath.EvalSymlinks(workspace)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(observed)) != canonical {
				t.Fatalf("generator root=%q want %q", observed, canonical)
			}
			// Empty direct evidence still selects the configured project root.
			resp = servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(`{"gate_name":"docs_current","evidence_json":"{}"}`))
			servertest.AssertNoProtocolError(t, resp)
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				t.Fatal(err)
			}
			if result.Passed == workspaceCurrent {
				t.Fatalf("empty evidence failed to select project root: %s", resp.Result)
			}
		})
	}
}

func TestDocsCurrentRefusesUnallowlistedWorkspace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, outside := t.TempDir(), t.TempDir()
	seedDocsWorkspace(t, root, true)
	seedDocsWorkspace(t, outside, true)
	server := servertest.NewServer(t, root)
	evidence, err := json.Marshal(map[string]string{"root": outside})
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(map[string]string{"gate_name": "docs_current", "evidence_json": string(evidence)})
	if err != nil {
		t.Fatal(err)
	}
	resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", params)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "review_roots") {
		t.Fatalf("want root allowlist remediation, got %+v", resp.Error)
	}
	if _, err := os.Stat(filepath.Join(outside, "generator-root")); !os.IsNotExist(err) {
		t.Fatalf("refused root executed generator: %v", err)
	}
}

func TestDocsCurrentWorkflowTransitionWorkspace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, workspace := t.TempDir(), t.TempDir()
	seedDocsWorkspace(t, root, false)
	seedDocsWorkspace(t, workspace, true)
	server := servertest.NewServer(t, root, weftlocal.WithReviewRoots([]string{workspace}))
	workflow := `process: {name: docs-root}
initial: pending
states:
 - {name: pending}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: pending, to: [done]}
gates: {docs_current: {}}
gate_bindings:
 - {transition: {from: pending, to: done}, gate: docs_current, auto: true}
`
	evidence, err := json.Marshal(coreworker.WorkflowGateInput{Root: workspace, TaskID: "task"})
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(map[string]string{"workflow_yaml": workflow, "from": "pending", "to": "done", "evidence_json": string(evidence)})
	if err != nil {
		t.Fatal(err)
	}
	resp := servertest.StdioRoundtrip(t, server, "workflows", "transition", params)
	servertest.AssertNoProtocolError(t, resp)
	result := servertest.DecodeTransitionResult(t, resp)
	if !result.Passed {
		t.Fatalf("transition used wrong workspace: %+v", result)
	}
}

func TestDocsCurrentManagedLeaseRootAdmission(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("managed worktree serialization requires unix")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip(err)
	}
	source := t.TempDir()
	seedDocsWorkspace(t, source, false)
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial"}} {
		out, err := exec.Command("git", append([]string{"-C", source}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	ref := executor.LeaseRef{Token: "docs-lease", Generation: "1"}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(t.TempDir(), "managed"), SourceRoot: source, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := provider.Provision(t.Context(), executor.ProvisionOpts{RunID: "fixture-run", TaskID: "docs-task", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	rel, err := filepath.Rel(source, ws.RootDir)
	if err != nil || !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		t.Fatalf("fixture root is lexically admitted: %s %v", rel, err)
	}
	body := "<!-- weft:generated id=currency -->\ncurrent\n<!-- /weft:generated id=currency -->\n"
	if err := os.WriteFile(filepath.Join(ws.RootDir, "currency.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	// No additive review root: admission must come from the linked repository.
	server := servertest.NewServer(t, source)
	evidence, err := json.Marshal(coreworker.WorkflowGateInput{Root: ws.RootDir, TaskID: "docs-task"})
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(map[string]string{"gate_name": "docs_current", "evidence_json": string(evidence)})
	if err != nil {
		t.Fatal(err)
	}
	response := servertest.StdioRoundtrip(t, server, "gates", "evaluate", params)
	servertest.AssertNoProtocolError(t, response)
	var result struct {
		Passed bool `json:"passed"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Passed {
		t.Fatalf("managed lease root was not evaluated: %s", response.Result)
	}
	observed, err := os.ReadFile(filepath.Join(ws.RootDir, "generator-root"))
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(ws.RootDir)
	if err != nil || strings.TrimSpace(string(observed)) != canonical {
		t.Fatalf("generator ran outside lease: %s %v", observed, err)
	}
	if _, err := os.Stat(filepath.Join(source, "generator-root")); !os.IsNotExist(err) {
		t.Fatalf("gate ran in source: %v", err)
	}
}
