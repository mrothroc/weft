package claude

import (
	"testing"

	"wefthq.dev/weft/internal/executor"
)

func TestParseOutput_Completion(t *testing.T) {
	output := "All tests pass. Implementation complete.\nChanges committed."
	events := ParseOutput(output)

	hasComplete := false
	for _, e := range events {
		if _, ok := e.(executor.CompleteEvent); ok {
			hasComplete = true
		}
	}
	if !hasComplete {
		t.Error("expected CompleteEvent for successful output")
	}
}

func TestParseOutput_Failure(t *testing.T) {
	output := "Attempting to build...\nError: compilation failed\nPlease fix the syntax."
	events := ParseOutput(output)

	hasFailed := false
	for _, e := range events {
		if fe, ok := e.(executor.FailedEvent); ok {
			hasFailed = true
			if fe.Reason == "" {
				t.Error("FailedEvent should have a reason")
			}
		}
	}
	if !hasFailed {
		t.Error("expected FailedEvent for error output")
	}
}

func TestParseOutput_Progress(t *testing.T) {
	output := "Step 2 of 4: implementing handlers\n50% complete"
	events := ParseOutput(output)

	progressCount := 0
	for _, e := range events {
		if pe, ok := e.(executor.ProgressEvent); ok {
			progressCount++
			if pe.Percentage <= 0 {
				t.Errorf("percentage = %d, want > 0", pe.Percentage)
			}
		}
	}
	if progressCount < 1 {
		t.Errorf("expected at least 1 ProgressEvent, got %d", progressCount)
	}
}

func TestParseOutput_Escalation(t *testing.T) {
	output := "I've reviewed the code.\nI need clarification on the API contract.\nShould I use REST or gRPC?"
	events := ParseOutput(output)

	hasEscalate := false
	for _, e := range events {
		if ee, ok := e.(executor.EscalateEvent); ok {
			hasEscalate = true
			if ee.Question == "" {
				t.Error("EscalateEvent should have a question")
			}
		}
	}
	if !hasEscalate {
		t.Error("expected EscalateEvent for clarification output")
	}
}

func TestParseOutput_Empty(t *testing.T) {
	events := ParseOutput("")
	if len(events) != 1 {
		t.Fatalf("expected 1 event for empty output, got %d", len(events))
	}
	if _, ok := events[0].(executor.FailedEvent); !ok {
		t.Error("empty output should produce FailedEvent")
	}
}

func TestParseOutput_MixedProgressAndCompletion(t *testing.T) {
	output := "Step 3 of 5: testing\nAll tests pass.\nImplementation complete."
	events := ParseOutput(output)

	hasProgress := false
	hasComplete := false
	for _, e := range events {
		if _, ok := e.(executor.ProgressEvent); ok {
			hasProgress = true
		}
		if _, ok := e.(executor.CompleteEvent); ok {
			hasComplete = true
		}
	}
	if !hasProgress {
		t.Error("expected ProgressEvent")
	}
	if !hasComplete {
		t.Error("expected CompleteEvent")
	}
}

func TestParseOutput_StepPercentage(t *testing.T) {
	output := "Step 2 of 4: working on it"
	events := ParseOutput(output)

	for _, e := range events {
		if pe, ok := e.(executor.ProgressEvent); ok {
			if pe.Percentage != 50 {
				t.Errorf("percentage = %d, want 50 (2/4)", pe.Percentage)
			}
			return
		}
	}
	t.Error("expected ProgressEvent from step pattern")
}
