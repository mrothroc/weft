package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
	coreprocess "wefthq.dev/weft/core/process"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

func TestGenerateDerivesValidProjectWorkflowWithDocsGate(t *testing.T) {
	source := sdlccontract.MustRead("software-engineering")
	data, err := generate(source)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !bytes.HasPrefix(data, []byte(generatedHeader)) {
		t.Fatal("generated workflow is missing its provenance header")
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := coreprocess.Load(context.Background(), root, "")
	if err != nil {
		t.Fatalf("Load generated project workflow: %v", err)
	}
	want, err := coreprocess.ParseAndValidate(source, "canonical")
	if err != nil {
		t.Fatalf("parse canonical workflow: %v", err)
	}

	if got.Name != "weft-development" {
		t.Errorf("Name = %q", got.Name)
	}
	if got.Version != want.Version || got.Initial != want.Initial {
		t.Errorf("version/initial = %q/%q, want %q/%q", got.Version, got.Initial, want.Version, want.Initial)
	}
	if !reflect.DeepEqual(got.States, want.States) || !reflect.DeepEqual(got.Transitions, want.Transitions) {
		t.Error("generated workflow changed canonical states or transitions")
	}
	if !reflect.DeepEqual(got.Universal, want.Universal) ||
		!reflect.DeepEqual(got.Preconditions, want.Preconditions) ||
		!reflect.DeepEqual(got.Hints, want.Hints) ||
		!reflect.DeepEqual(got.Escalations, want.Escalations) ||
		!reflect.DeepEqual(got.Params, want.Params) {
		t.Error("generated workflow changed canonical behavior outside gates")
	}
	if len(got.GateBindings) != len(want.GateBindings)+1 {
		t.Fatalf("gate bindings = %d, want %d", len(got.GateBindings), len(want.GateBindings)+1)
	}
	if !reflect.DeepEqual(got.GateBindings[:len(want.GateBindings)], want.GateBindings) {
		t.Error("generated workflow changed canonical gate bindings")
	}
	var found bool
	for _, binding := range got.GateBindings {
		if binding.Gate == "docs_current" {
			found = binding.From == "in_progress" && binding.To == "verified" && binding.Auto
		}
	}
	if !found {
		t.Error("missing auto docs_current binding on in_progress -> verified")
	}
	if _, ok := got.Gates["docs_current"]; !ok {
		t.Error("missing docs_current gate declaration")
	}
	if len(got.Gates) != len(want.Gates)+1 {
		t.Errorf("gate declarations = %d, want %d", len(got.Gates), len(want.Gates)+1)
	}
	for name := range want.Gates {
		if _, ok := got.Gates[name]; !ok {
			t.Errorf("missing canonical gate declaration %q", name)
		}
	}
	for name, gate := range got.Gates {
		if len(gate.Deterministic) != 0 || len(gate.Stochastic) != 0 || len(gate.Dimensions) != 0 || gate.Threshold != 0 {
			t.Errorf("gate %q has a non-empty project-local body: %+v", name, gate)
		}
	}
}

func TestGenerateIsDeterministic(t *testing.T) {
	source := sdlccontract.MustRead("software-engineering")
	first, err := generate(source)
	if err != nil {
		t.Fatal(err)
	}
	second, err := generate(source)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("generate returned different bytes for identical input")
	}
}

func TestGenerateDeclaresVerificationGoTest(t *testing.T) {
	data, err := generate(sdlccontract.MustRead("software-engineering"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Verification struct {
			Commands    *yaml.Node `yaml:"commands"`
			Environment *yaml.Node `yaml:"environment"`
			GoTest      []string   `yaml:"go_test"`
			TestTimeout string     `yaml:"test_timeout"`
		} `yaml:"verification"`
	}
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"go", "run", "-tags=weft_repo_lint", "./tools/verification-go-test", "--", "test"}
	if got.Verification.Commands != nil || got.Verification.Environment != nil || !reflect.DeepEqual(got.Verification.GoTest, want) || got.Verification.TestTimeout != "15m" {
		t.Fatalf("verification = %+v, want go_test %v and test_timeout 15m", got.Verification, want)
	}
}

func TestGenerateRejectsMissingRequiredStructure(t *testing.T) {
	if _, err := generate([]byte("process: {name: x}\n")); err == nil {
		t.Fatal("generate accepted a workflow without required structure")
	}
}
