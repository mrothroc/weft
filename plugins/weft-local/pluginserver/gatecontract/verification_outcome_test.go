package gatecontract_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

func TestVerificationCatalogPreservesNotApplicableAndHumanDecision(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		name   string
		module bool
	}{
		{"not_applicable", false},
		{"launch_failure", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.module {
				if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.invalid/fixture\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			server := servertest.NewServer(t, root)
			response := servertest.StdioRoundtrip(t, server, "gates", "evaluate", gateEvaluateParamsJSON(t, "verification", root, ""))
			servertest.AssertNoProtocolError(t, response)
			wire, err := plugin.DecodeGateResult("verification", "gates", response.Result)
			if err != nil {
				t.Fatal(err)
			}
			result, disposition, err := pluginruntime.GateResultFromNeutralResult("verification", wire)
			if err != nil {
				t.Fatal(err)
			}
			if result.Passed {
				t.Fatalf("expected no recorded pass: %+v", result)
			}
			if tc.module {
				if len(result.Violations) < 1 || result.Violations[0].Type != "environment" ||
					!strings.Contains(result.Violations[0].Description, "executable file not found") ||
					!workflow.NewProvider().ShouldEscalate(result.Violations, result.Annotations) {
					t.Fatalf("launch failure lost its diagnostic or human routing: %+v", result)
				}
			} else if disposition != tc.name || len(result.Violations) != 0 {
				t.Fatalf("want catalog not-applicable disposition, got %q: %+v", disposition, result)
			}
		})
	}
}

func TestVerificationRejectsUnadmittedCommandRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(filepath.Join(dir, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		config := verificationWorkflow + "verification: {commands: [[./check]]}\n"
		if err := os.WriteFile(filepath.Join(dir, ".weft", "process.yaml"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "check"), []byte("#!/bin/sh\nprintf ran > observed\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	response := servertest.StdioRoundtrip(t, servertest.NewServer(t, root), "gates", "evaluate", gateEvaluateParamsJSON(t, "verification", outside, ""))
	if response.Error == nil || !strings.Contains(response.Error.Message, "outside the review-root allowlist") {
		t.Errorf("wanted out-of-root refusal, got %+v", response)
	}
	if _, err := os.Stat(filepath.Join(outside, "observed")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("out-of-root command executed: %v", err)
	}
	response = servertest.StdioRoundtrip(t, servertest.NewServer(t, root), "gates", "evaluate", gateEvaluateParamsJSON(t, "verification", root, ""))
	servertest.AssertNoProtocolError(t, response)
	if got, err := os.ReadFile(filepath.Join(root, "observed")); err != nil || string(got) != "ran" {
		t.Errorf("admitted command did not run: %q, %v", got, err)
	}
}

func TestCatalogNotApplicableResultValidation(t *testing.T) {
	for _, raw := range []string{
		`{"passed":true,"not_applicable":true,"reason":"none","violations":[],"gate_name":"fixture"}`,
		`{"passed":false,"not_applicable":true,"violations":[],"gate_name":"fixture"}`,
		`{"passed":false,"not_applicable":true,"reason":"none","violations":[{"type":"fixture","description":"rejected","severity":"INFO"}],"gate_name":"fixture"}`,
		`{"passed":false,"violations":[],"violation_annotations":[{"action_class":"fixture"}],"gate_name":"fixture"}`,
	} {
		if _, err := plugin.DecodeGateResult("fixture", "gates", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted contradictory result %s", raw)
		}
	}
}

func TestVerificationEnvironmentStdio(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	config := verificationWorkflow + "verification: {commands: [[/bin/test, -n, ok]], environment: {required: [GOTMPDIR], image: build:stable}}\n"
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	server := servertest.NewServer(t, root)
	for _, value := range []string{"", "sentinel-value"} {
		t.Setenv("GOTMPDIR", value)
		response := servertest.StdioRoundtrip(t, server, "gates", "evaluate", gateEvaluateParamsJSON(t, "verification", root, ""))
		servertest.AssertNoProtocolError(t, response)
		wire, err := plugin.DecodeGateResult("verification", "gates", response.Result)
		if err != nil {
			t.Fatal(err)
		}
		result, _, err := pluginruntime.GateResultFromNeutralResult("verification", wire)
		if err != nil || len(result.Evidence) != 0 || strings.Contains(string(response.Result), "sentinel-value") {
			t.Fatalf("unsafe authoring result: %v %+v", err, result)
		}
		if value == "" {
			if result.Passed || len(result.Violations) == 0 || result.Violations[0].Type != "missing_env" || !strings.Contains(result.Violations[0].Description, "GOTMPDIR") || !workflow.NewProvider().ShouldEscalate(result.Violations, result.Annotations) {
				t.Fatalf("lost refusal: %+v", result)
			}
		} else if !result.Passed || !strings.Contains(result.Reason, "image_unverifiable") || !strings.Contains(result.Reason, "build:stable") {
			t.Fatalf("missing image report: %+v", result)
		}
	}
}
