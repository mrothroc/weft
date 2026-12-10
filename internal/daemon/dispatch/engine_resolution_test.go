package dispatch

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestLocalEngineSelectionRetainsAmbiguity(t *testing.T) {
	for _, names := range [][]string{nil, {"beta", "alpha"}} {
		_, err := ResolveLocalEngine("", names)
		var required *executor.ExecutorRequiredError
		if !errors.As(err, &required) || required.ReasonCode() != executor.ExecutorRequired {
			t.Fatalf("missing selection lost its type: %v", err)
		}
		for _, name := range names {
			if !strings.Contains(err.Error(), name) {
				t.Fatalf("diagnostic omitted %q: %v", name, err)
			}
		}
	}
	if name, err := ResolveLocalEngine("", []string{"sole"}); err != nil || name != "sole" {
		t.Fatalf("sole selection changed: %q %v", name, err)
	}
	_, err := ResolveLocalEngine("unknown", []string{"sole"})
	var unavailable *executor.EngineUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("explicit unknown selection: %v", err)
	}
}

func TestEngineUnavailableCausePreservesSettledFailure(t *testing.T) {
	for _, cause := range []error{&executor.EngineUnavailableError{Engine: "missing"}, &executor.ExecutorRequiredError{}} {
		settled := errors.Join(&executor.HandledRunError{Reason: "fixture"}, cause)
		if !settledDispatchError(settled) {
			t.Fatalf("known engine failure became infrastructure: %v", settled)
		}
		if settledDispatchError(errors.Join(settled, errors.New("cleanup failed"))) {
			t.Fatal("cleanup failure hidden")
		}
		if settledDispatchError(errors.Join(settled, &executor.TerminalReportError{Err: errors.New("report refused")})) {
			t.Fatal("refused report hidden")
		}
	}
}

func TestUnknownLocalEngineRefusalRetainsAvailableNames(t *testing.T) {
	_, err := ResolveLocalEngine("missing", []string{"beta", "alpha"})
	var unavailable *executor.EngineUnavailableError
	if !errors.As(err, &unavailable) || unavailable.ReasonCode() != executor.StageEngineUnavailable {
		t.Fatalf("lost typed refusal: %v", err)
	}
	if !strings.Contains(err.Error(), `unknown local executor "missing"`) || !strings.Contains(err.Error(), "available executors: alpha, beta") {
		t.Fatalf("lost operator detail: %v", err)
	}
}

func TestRegistryEngineSelection(t *testing.T) {
	registry := reviewRegistry(t)
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "alias", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name            string
		inventory       []string
		requested, want string
		refused         bool
	}{
		{"explicit-alias", []string{"fixture"}, "alias", "alias", false},
		{"sole", []string{"fixture"}, "", "fixture", false},
		{"zero", nil, "", "", true},
		{"ambiguous", []string{"fixture", "alias"}, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := registry.SetInventoryNames(tc.inventory); err != nil {
				t.Fatal(err)
			}
			got, err := ResolveRegistryEngine(registry, tc.requested, "")
			if (err != nil) != tc.refused || got != tc.want {
				t.Fatalf("engine=%q err=%v want=%q refused=%v", got, err, tc.want, tc.refused)
			}
		})
	}
	if _, err := ResolveRegistryEngine(nil, "fixture", ""); err == nil {
		t.Fatal("nil registry accepted")
	}
}
