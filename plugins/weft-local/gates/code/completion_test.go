package code

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCompleteStaticEvaluationAndVeto(t *testing.T) {
	result, err := NewStaticGate().EvaluateComplete(context.Background(), CodeInput{Files: []CodeFile{{Path: "file.txt", Content: "harmless"}}})
	if err != nil || result == nil || !result.Complete || len(result.Findings) != 0 || result.Completed[0] != result.Applicable[0] {
		t.Fatalf("zero findings must be complete: %+v/%v", result, err)
	}
	for _, severity := range []string{"HIGH", "CRITICAL"} {
		if ScopedDisposition([]Finding{{Severity: severity, Category: "Security"}}, 99) != DispositionNeedsRevision {
			t.Fatalf("%s weighted-pass blocker approved", severity)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewStaticGate().EvaluateComplete(ctx, CodeInput{Files: []CodeFile{{Path: "file.txt"}}}); err == nil {
		t.Fatal("cancellation counted as complete")
	}
	if _, err := NewStaticGate().EvaluateComplete(context.Background(), CodeInput{}); err == nil {
		t.Fatal("empty evaluation counted as complete")
	}
	if _, err := NewStaticGate().EvaluateComplete(context.Background(), CodeInput{Files: []CodeFile{{Path: "bad.go", Content: "package broken {"}}}); err == nil {
		t.Fatal("parse inability counted as complete")
	}
	if _, err := NewStaticGate().EvaluateComplete(context.Background(), CodeInput{Files: []CodeFile{{Path: "large.txt", Content: strings.Repeat("x", scannerMaxBufferSize+1)}}}); err == nil {
		t.Fatal("scanner inability counted as complete")
	}
}

func TestStaticResultRejectsNilEmptyAndPartial(t *testing.T) {
	for _, result := range []*Evaluation{nil, {}, {Complete: true, Applicable: []int{1}, Completed: []int{1}}, {Complete: true, Findings: []Finding{}, Applicable: []int{2}, Completed: []int{1}}} {
		if err := result.Validate(1); err == nil {
			t.Fatalf("nil/empty/partial result admitted: %+v", result)
		}
	}
	valid := &Evaluation{Complete: true, Findings: []Finding{}, Applicable: []int{1}, Completed: []int{1}}
	if err := valid.Validate(1); err != nil {
		t.Fatalf("complete zero findings refused: %v", err)
	}
}

func TestEmptyLineChecksHonorCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checkLineFindingsComplete(ctx, CodeFile{Path: "file.txt"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("empty checks ignored cancellation: %v", err)
	}
	if findings, err := checkLineFindingsComplete(context.Background(), CodeFile{Path: "file.txt"}); err != nil || len(findings) != 0 {
		t.Fatalf("uncancelled empty checks: %+v/%v", findings, err)
	}
}
