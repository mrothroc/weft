package runtime

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func gateCLI(t *testing.T, root string, args ...string) (int, map[string]any, string) {
	t.Helper()
	return gateCLIWithScriptRoot(t, root, root, args...)
}

func gateCLIWithScriptRoot(t *testing.T, root, scriptRoot string, args ...string) (int, map[string]any, string) {
	t.Helper()
	cmd := exec.Command(e2eutil.HeadBinary(t, "gateCLIWithScriptRoot"), append([]string{"gate", "run"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{
		"HOME=" + root,
		"WEFT_RUNTIME_DIR=" + e2eutil.PrivateRuntimeRoot(t),
		"PATH=" + os.Getenv("PATH"),
		"WEFT_NO_KEYCHAIN=1",
		"WEFT_PLUGIN_ENV_MODE=enforce",
		"WEFT_GATE_SCRIPT_ROOT=" + scriptRoot,
		"WEFT_BUNDLED_PLUGIN_CACHE=" + filepath.Join(root, "cache"),
	}
	var out, diag strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &diag
	err := cmd.Run()
	exit := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(out.String()), &envelope); err != nil {
		t.Fatalf("exit=%d, invalid envelope %q: %v; stderr=%s", exit, out.String(), err, diag.String())
	}
	if envelope["status"] == "error" {
		body, ok := envelope["error"].(map[string]any)
		if !ok || len(body) != 3 || body["code"] != envelope["code"] {
			t.Fatalf("unexpected canonical error body: %s", out.String())
		}
		details, ok := body["details"].(map[string]any)
		if !ok {
			t.Fatalf("missing error details: %s", out.String())
		}
		if next, ok := details["next_action"].(string); !ok || next == "" {
			t.Fatalf("missing error.details.next_action: %s", out.String())
		}
	}
	return exit, envelope, diag.String()
}

func TestGateCLIContract(t *testing.T) {
	t.Run("docs-workspace-and-default", func(t *testing.T) {
		root := t.TempDir()
		workspace := filepath.Join(root, "workspace")
		if err := os.Mkdir(workspace, 0700); err != nil {
			t.Fatal(err)
		}
		for _, fixture := range []struct {
			root    string
			current bool
		}{{root, false}, {workspace, true}} {
			cmd := exec.Command("sh", "-c", "set -eu\n"+e2eutil.DocsCurrencySeedScript(fixture.current, filepath.Join(fixture.root, "generator-root")))
			cmd.Dir = fixture.root
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("seed docs: %v %s", err, out)
			}
		}
		evidence, err := json.Marshal(map[string]string{"root": workspace})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			evidence string
			exit     int
			passed   bool
		}{{"{}", 2, false}, {string(evidence), 0, true}} {
			exit, result, _ := gateCLI(t, root, "docs_current", "--evidence", tc.evidence)
			if exit != tc.exit || result["passed"] != tc.passed {
				t.Fatalf("evidence=%s exit=%d result=%v", tc.evidence, exit, result)
			}
		}
	})
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	if err := os.WriteFile(filepath.Join(root, "check"), []byte("#!/bin/sh\ncase \"$1\" in\nhigh) echo '{\"type\":\"deliberate\",\"description\":\"control\",\"severity\":\"HIGH\"}';;\nstray) echo debug;;\nclean) :;;\nesac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "evidence.json"), []byte(`{"script_path":"check","args":["clean"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("unset-script-root", func(t *testing.T) {
		exit, e, _ := gateCLIWithScriptRoot(t, root, "", "script_runner", "--evidence", `{"script_path":"check"}`)
		if exit != 7 || e["code"] != "GATE_ERROR" || e["passed"] != nil {
			t.Fatalf("exit=%d %v", exit, e)
		}
	})
	for _, tc := range []struct {
		name         string
		args         []string
		exit         int
		status, code string
		passed       any
	}{
		{"file", []string{"script_runner", "--evidence-file", "evidence.json"}, 0, "passed", "GATE_PASSED", true},
		{"missing-file", []string{"script_runner", "--evidence-file", "missing.json"}, 4, "error", "MALFORMED_EVIDENCE", nil},
		{"high", []string{"script_runner", "--evidence", `{"script_path":"check","args":["high"]}`}, 2, "failed", "GATE_FAILED", false},
		{"clean", []string{"script_runner", "--evidence", `{"script_path":"check","args":["clean"]}`}, 0, "passed", "GATE_PASSED", true},
		{"script-context", []string{"script_runner", "--evidence", `{"script_path":"check","args":["clean"],"task_id":"task","title":"title","description":"description","acceptance":"acceptance"}`}, 0, "passed", "GATE_PASSED", true},
		{"script-worker-only", []string{"script_runner", "--evidence", `{"task_id":"task"}`}, 4, "error", "MALFORMED_EVIDENCE", nil},
		{"stray", []string{"script_runner", "--evidence", `{"script_path":"check","args":["stray"]}`}, 2, "failed", "GATE_FAILED", false},
		{"unknown", []string{"not-declared", "--evidence", "{}"}, 3, "error", "GATE_NOT_FOUND", nil},
		{"null", []string{"verification", "--evidence", "null"}, 4, "error", "MALFORMED_EVIDENCE", nil},
		{"type", []string{"acceptance_check", "--evidence", `{"root":false}`}, 4, "error", "MALFORMED_EVIDENCE", nil},
		{"no-source", []string{"verification"}, 8, "error", "INVALID_INVOCATION", nil},
		{"both", []string{"verification", "--evidence", "{}", "--evidence-file", "x"}, 8, "error", "INVALID_INVOCATION", nil},
		{"zero-timeout", []string{"verification", "--evidence", "{}", "--timeout", "0s"}, 8, "error", "INVALID_INVOCATION", nil},
		{"invalid-timeout", []string{"verification", "--evidence", "{}", "--timeout", "oops"}, 8, "error", "INVALID_INVOCATION", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exit, e, _ := gateCLI(t, root, tc.args...)
			if exit != tc.exit || e["status"] != tc.status || e["code"] != tc.code || e["passed"] != tc.passed {
				t.Fatalf("exit=%d envelope=%v", exit, e)
			}
			if tc.passed == nil && e["result"] != nil {
				t.Fatalf("error carried result: %v", e)
			}
			if tc.name == "script-worker-only" && !strings.Contains(e["error"].(map[string]any)["message"].(string), "worker supplies no script_path") {
				t.Fatalf("missing binding precondition diagnostic: %v", e)
			}
			if tc.name == "high" {
				v := e["violations"].([]any)
				if len(v) != 1 || v[0].(map[string]any)["severity"] != "HIGH" {
					t.Fatal(v)
				}
			}
			if tc.name == "stray" {
				v := e["violations"].([]any)[0].(map[string]any)
				if v["type"] != "script_output_invalid" {
					t.Fatal(v)
				}
				d := v["description"].(string)
				if !strings.Contains(d, "stdout") || !strings.Contains(d, "stderr") {
					t.Fatal(d)
				}
			}
		})
	}
}

// This proves provider transport and routing only, not any real cloud policy.
func TestGateProviderTransport(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "provider")
	build := exec.Command("go", "build", "-o", binary, filepath.Join(e2eutil.FindRepoRoot(), "test/e2e/testdata/gate-provider"))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v %s", err, out)
	}
	root := t.TempDir()
	dir := filepath.Join(root, ".weft", "plugins", "fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	manifest := map[string]any{
		"name":      "fixture",
		"version":   "0.1.0",
		"transport": "stdio",
		"binary":    binary,
		"components": map[string]any{
			"review": map[string]any{
				"enabled":            true,
				"handles_gate_types": []string{"sample", "plan_structure"},
				"config": map[string]any{"review_kind_by_type": map[string][]string{
					"sample": {"fixture-kind"}, "plan_structure": {},
				}},
			},
		},
	}
	data, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode         string
		exit         int
		code, reason string
	}{
		{"pass", 0, "GATE_PASSED", ""},
		{"fail", 2, "GATE_FAILED", ""},
		{"unknown", 3, "GATE_NOT_FOUND", ""},
		{"unsupported", 6, "GATE_CANNOT_BE_DRIVEN", ""},
		{"missing-passed", 7, "GATE_ERROR", ""},
		{"null", 7, "GATE_ERROR", ""},
		{"internal", 5, "PLUGIN_UNAVAILABLE", "provider_error"},
		{"crash", 5, "PLUGIN_UNAVAILABLE", "plugin_disconnected"},
		{"slow", 5, "PLUGIN_UNAVAILABLE", "evaluation_deadline"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			raw := `{"review_kind":"fixture-kind","project_data":{"mode":"` + tc.mode + `","opaque":[1,2]}}`
			args := []string{"sample", "--evidence", raw}
			if tc.mode == "slow" {
				args = append(args, "--timeout", "50ms")
			}
			exit, e, _ := gateCLI(t, root, args...)
			if exit != tc.exit || e["code"] != tc.code || e["surface"] != "review" || e["provider"] != "fixture" {
				t.Fatalf("exit=%d envelope=%v", exit, e)
			}
			if e["guidance"] != "Provider gates take evidence in project_data within the review request object. Supply the required review_kind for the selected review type. This result describes only the selected live provider." {
				t.Fatal(e)
			}
			if tc.reason != "" {
				t.Logf("mode=%s exit=%d code=%s reason=%v", tc.mode, exit, e["code"], e["error"].(map[string]any)["details"].(map[string]any)["reason"])
				if e["error"].(map[string]any)["details"].(map[string]any)["reason"] != tc.reason {
					t.Fatal(e)
				}
			}
			if tc.mode == "pass" {
				details := e["result"].(map[string]any)["details"].(map[string]any)
				if details["gate_name"] != "sample" || details["review_kind"] != "fixture-kind" || len(details["project_data"].(map[string]any)["opaque"].([]any)) != 2 {
					t.Fatal(details)
				}
			}
		})
	}
	t.Run("ambiguous", func(t *testing.T) {
		exit, e, _ := gateCLI(t, root, "plan_structure", "--evidence", "{}")
		if exit != 6 || e["code"] != "GATE_CANNOT_BE_DRIVEN" {
			t.Fatalf("exit=%d %v", exit, e)
		}
	})
	t.Run("conflicting-name", func(t *testing.T) {
		exit, e, _ := gateCLI(t, root, "sample", "--evidence", `{"gate_name":"different","review_kind":"fixture-kind","project_data":{}}`)
		if exit != 4 || e["code"] != "MALFORMED_EVIDENCE" {
			t.Fatalf("exit=%d %v", exit, e)
		}
	})
	t.Run("missing-kind", func(t *testing.T) {
		exit, e, _ := gateCLI(t, root, "sample", "--evidence", `{"project_data":{}}`)
		if exit != 4 || e["code"] != "MALFORMED_EVIDENCE" {
			t.Fatalf("exit=%d %v", exit, e)
		}
		body := e["error"].(map[string]any)
		if body["message"] != `selector "sample" requires review_kind "fixture-kind"` {
			t.Fatalf("unexpected missing-kind diagnostic: %v", body)
		}
	})
	t.Run("startup", func(t *testing.T) {
		startup := filepath.Join(filepath.Dir(binary), "startup")
		if err := os.Symlink(binary, startup); err != nil {
			t.Fatal(err)
		}
		manifest["binary"] = startup
		manifest["components"] = map[string]any{"storage": map[string]any{"enabled": true}, "review": map[string]any{"enabled": true}}
		// Shadow bundled storage by name too: failed activation cannot quietly select it.
		manifest["name"] = "weft-local"
		data, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), data, 0600); err != nil {
			t.Fatal(err)
		}
		exit, e, _ := gateCLI(t, root, "sample", "--surface", "review", "--evidence", "{}")

		body := e["error"].(map[string]any)
		if exit != 5 || e["code"] != "PLUGIN_UNAVAILABLE" || body["details"].(map[string]any)["reason"] != "activation_failure" {
			t.Fatalf("exit=%d reason=%v, want 5/activation_failure: %v", exit, body["details"].(map[string]any)["reason"], e)
		}
		message := body["message"].(string)
		if !strings.Contains(message, "weft-local") || !strings.Contains(message, "handshake") || !strings.Contains(message, "plugin_eof") {
			t.Fatalf("missing named handshake cause: %q", message)
		}
		if e["status"] != "error" || e["passed"] != nil || e["result"] != nil {
			t.Fatalf("invalid startup envelope: %v", e)
		}
	})
}

func TestGateEmptyDirectory(t *testing.T) {
	root := t.TempDir()
	exit, e, _ := gateCLI(t, root, "sample", "--evidence", "{}")
	if exit != 5 || e["code"] != "PLUGIN_UNAVAILABLE" || e["passed"] != nil || e["result"] != nil {
		t.Fatalf("exit=%d %v", exit, e)
	}
	body := e["error"].(map[string]any)
	// Outside a project the refusal names the missing store and points at weft init.
	message, _ := body["message"].(string)
	if !strings.HasPrefix(message, "NO_PROJECT_STORE:") || !strings.Contains(message, "weft init") || body["details"].(map[string]any)["reason"] != "startup_failure" {
		t.Fatal(body)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("startup created project: %v", err)
	}
}

func TestGateHelpContract(t *testing.T) {
	cmd := exec.Command(e2eutil.HeadBinary(t, "TestGateHelpContract"), "gate", "run", "--help")
	root := t.TempDir()
	cmd.Dir = root
	cmd.Env = []string{"HOME=" + root, "PATH=" + os.Getenv("PATH"), "WEFT_NO_KEYCHAIN=1"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"Requires an initialized weft project for normal plugin startup; run weft init.",
		"Host in-process gates cannot be driven by this command.",
	} {
		if !strings.Contains(string(out), line) {
			t.Errorf("help missing %q", line)
		}
	}
	manifestPath := filepath.Join(e2eutil.FindRepoRoot(), "plugins", "weft-local", "plugin.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Bundle struct {
			Gates []struct {
				Name         string `yaml:"name"`
				EvidenceHelp string `yaml:"evidence_help"`
			} `yaml:"gates"`
		} `yaml:"bundle"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("parse %s: %v", manifestPath, err)
	}
	if len(manifest.Bundle.Gates) == 0 {
		t.Fatalf("%s: bundle.gates must not be empty", manifestPath)
	}
	for _, gate := range manifest.Bundle.Gates {
		line := gate.Name + ": " + gate.EvidenceHelp
		if !strings.Contains(string(out), line) {
			t.Errorf("help missing %q", line)
		}
	}
}

func TestGateSevenImplementations(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	if err := os.WriteFile(filepath.Join(root, "check"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if err := config.WriteKey(root, "review_roots", []string{workspace}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module fixture\ngo 1.24\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "main.go"), []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runtimeEvidence, _ := json.Marshal(map[string]string{"root": workspace})
	for _, tc := range []struct {
		name, evidence string
		exit           int
		code           string
	}{
		{"plan_structure", "{}", 2, "GATE_FAILED"},
		{"design_completeness", "{}", 2, "GATE_FAILED"},
		{"docs_current", "{}", 2, "GATE_FAILED"},
		{"stochastic_evidence", `{"evidence":"control"}`, 0, "GATE_PASSED"},
		{"script_runner", `{"script_path":"check"}`, 0, "GATE_PASSED"},
		{"verification", string(runtimeEvidence), 0, "GATE_PASSED"},
		{"acceptance_check", string(runtimeEvidence), 0, "GATE_PASSED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exit, e, _ := gateCLI(t, root, tc.name, "--evidence", tc.evidence)
			if exit != tc.exit || e["code"] != tc.code || e["gate_name"] != tc.name || e["result"] == nil {
				t.Fatalf("exit=%d %v", exit, e)
			}
			if tc.name == "acceptance_check" {
				result, ok := e["result"].(map[string]any)
				guidance, _ := e["guidance"].(string)
				if !ok || result["evaluation_skipped"] != true || !strings.Contains(guidance, "supplies no evaluated pass evidence") {
					t.Fatalf("non-Git acceptance approval omitted its evaluation skip: %v", e)
				}
			}
		})
	}
	t.Run("absent-review", func(t *testing.T) {
		exit, e, _ := gateCLI(t, root, "missing", "--surface", "review", "--evidence", "{}")
		if exit != 5 || e["code"] != "PLUGIN_UNAVAILABLE" || e["passed"] != nil {
			t.Fatalf("exit=%d %v", exit, e)
		}
		details := e["error"].(map[string]any)["details"].(map[string]any)
		if details["reason"] != "provider_unavailable" {
			t.Fatalf("absent provider must be refused before dispatch: %v", e)
		}
	})
	t.Run("script-configuration", func(t *testing.T) {
		exit, e, _ := gateCLI(t, root, "script_runner", "--evidence", `{"script_path":"missing"}`)
		if exit != 7 || e["code"] != "GATE_ERROR" || e["passed"] != nil {
			t.Fatalf("exit=%d %v", exit, e)
		}
	})
}

func TestGateAndOrdinaryInvocationErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		exit int
		gate bool
	}{
		{"gate-flag", []string{"gate", "run", "sample", "--bogus"}, 8, true},
		{"gate-mcp", []string{"gate", "run", "action=run"}, 8, true},
		{"ordinary-flag", []string{"version", "--bogus"}, 1, false},
		{"ordinary-mcp", []string{"tasks", "action=list"}, 1, false},
		{"ordinary-startup", []string{"tasks", "list"}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cmd := exec.Command(e2eutil.HeadBinary(t, "gate CLI contract"), tc.args...)
			cmd.Dir = root
			cmd.Env = []string{"HOME=" + root, "PATH=" + os.Getenv("PATH"), "WEFT_NO_KEYCHAIN=1"}
			var out, diag strings.Builder
			cmd.Stdout = &out
			cmd.Stderr = &diag
			err := cmd.Run()
			ee, ok := err.(*exec.ExitError)
			if !ok || ee.ExitCode() != tc.exit {
				t.Fatalf("error=%v stdout=%s stderr=%s", err, out.String(), diag.String())
			}
			if tc.gate {
				var e map[string]any
				if json.Unmarshal([]byte(out.String()), &e) != nil || e["code"] != "INVALID_INVOCATION" || e["passed"] != nil {
					t.Fatal(out.String())
				}
				if strings.Contains(diag.String(), `"schema_version"`) {
					t.Fatal("duplicate verdict on stderr")
				}
			} else if out.Len() != 0 || !strings.HasPrefix(diag.String(), "Error:") {
				t.Fatalf("ordinary formatting changed: %s %s", out.String(), diag.String())
			}
		})
	}
}

// Invalid evidence must be rejected before startup, even outside a project.
func TestGateMalformedBeforeStartup(t *testing.T) {
	for _, raw := range []string{"null", "[]", "broken"} {
		t.Run(raw, func(t *testing.T) {
			root := t.TempDir()
			exit, e, _ := gateCLI(t, root, "verification", "--evidence", raw)
			if exit != 4 || e["code"] != "MALFORMED_EVIDENCE" || e["passed"] != nil {
				t.Fatalf("exit=%d envelope=%v", exit, e)
			}
		})
	}
}

func TestGateReviewOwnerRanking(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "provider")
	build := exec.Command("go", "build", "-o", binary, filepath.Join(e2eutil.FindRepoRoot(), "test/e2e/testdata/gate-provider"))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v %s", err, out)
	}
	for _, typed := range []bool{true, false} {
		name := "empty_owner_refuses_boot"
		if typed {
			name = "typed_owner_beats_empty"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			plugins := []string{"aaa-review-empty"}
			if typed {
				plugins = append(plugins, "bbb-review-typed")
			}
			for _, name := range plugins {
				dir := filepath.Join(root, ".weft", "plugins", name)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				review := map[string]any{"enabled": true}
				if name == "bbb-review-typed" {
					review["handles_gate_types"] = []string{"code_review", "design_review"}
					review["config"] = map[string]any{"review_kind_by_type": map[string][]string{
						"code_review": {"change"}, "design_review": {"change"},
					}}
				}
				data, err := json.Marshal(map[string]any{"name": name, "version": "0.1.0", "transport": "stdio", "binary": binary, "components": map[string]any{"review": review}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			e2eutil.MarkProjectInitialized(t, root)
			exit, e, _ := gateCLI(t, root, "code_review", "--evidence", `{"project_data":{},"review_kind":"change"}`)
			if typed {
				if exit != 0 || e["code"] != "GATE_PASSED" || e["surface"] != "review" || e["provider"] != "bbb-review-typed" {
					t.Fatalf("exit=%d envelope=%v", exit, e)
				}
				return
			}
			if exit != 5 || e["code"] != "PLUGIN_UNAVAILABLE" {
				t.Fatalf("empty owner boot was not refused: exit=%d envelope=%v", exit, e)
			}
			body := e["error"].(map[string]any)
			message, _ := body["message"].(string)
			if !strings.Contains(message, "aaa-review-empty") || !strings.Contains(message, "handles_gate_types") || body["details"].(map[string]any)["reason"] != "startup_failure" {
				t.Fatalf("missing startup diagnostic: %v", e)
			}
		})
	}
}
