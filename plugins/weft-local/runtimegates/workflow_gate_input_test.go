package runtimegates

import (
	"testing"

	coreworker "wefthq.dev/weft/core/worker"
)

func TestExtractGateInput_String(t *testing.T) {
	root, ac, ok := extractGateInput("/tmp/work")
	if !ok || root != "/tmp/work" || ac != "" {
		t.Fatalf("extractGateInput(string) = (%q, %q, %v); want (/tmp/work, \"\", true)", root, ac, ok)
	}
}

func TestExtractGateInput_EmptyString(t *testing.T) {
	root, ac, ok := extractGateInput("")
	if ok || root != "" || ac != "" {
		t.Fatalf("extractGateInput(\"\") = (%q, %q, %v); want (\"\", \"\", false)", root, ac, ok)
	}
}

func TestExtractGateInput_Struct(t *testing.T) {
	in := coreworker.WorkflowGateInput{
		Root:       "/work",
		Acceptance: "ac body",
	}
	root, ac, ok := extractGateInput(in)
	if !ok || root != "/work" || ac != "ac body" {
		t.Fatalf("extractGateInput(struct) = (%q, %q, %v)", root, ac, ok)
	}
}

func TestExtractGateInput_PointerStruct(t *testing.T) {
	in := &coreworker.WorkflowGateInput{Root: "/p"}
	root, _, ok := extractGateInput(in)
	if !ok || root != "/p" {
		t.Fatalf("extractGateInput(*struct) failed: %q ok=%v", root, ok)
	}
}

func TestExtractGateInput_NilPointer(t *testing.T) {
	var in *coreworker.WorkflowGateInput
	_, _, ok := extractGateInput(in)
	if ok {
		t.Fatalf("expected ok=false for nil pointer")
	}
}

func TestExtractGateInput_UnknownType(t *testing.T) {
	_, _, ok := extractGateInput(42)
	if ok {
		t.Fatalf("expected ok=false for unsupported type")
	}
}
