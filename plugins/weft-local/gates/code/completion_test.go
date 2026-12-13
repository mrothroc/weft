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

// EvaluateComplete must give every finding the roster path of the file that
// produced it, so a downstream reviewer contract never has to parse the path
// back out of a message. Two files and three finding sources are covered: a
// code-quality line check and companion-test presence on a.go, and a security
// line check on b.go.
func TestEvaluateCompleteAttributesEveryFindingToItsFile(t *testing.T) {
	result, err := NewStaticGate().EvaluateComplete(context.Background(), CodeInput{Files: []CodeFile{
		{Path: "a.go", Content: "package a\n\n// TODO: fix\nfunc A() {}\n"},
		{Path: "b.go", Content: "package b\n\nvar key = \"AKIAIOSFODNN7EXAMPLE\"\n"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) == 0 {
		t.Fatal("expected findings")
	}
	produced := map[string]bool{}
	categories := map[string]bool{}
	for _, finding := range result.Findings {
		if finding.File == "" {
			t.Fatalf("finding has no file: %+v", finding)
		}
		if finding.File != "a.go" && finding.File != "b.go" {
			t.Fatalf("finding names foreign file %q: %+v", finding.File, finding)
		}
		produced[finding.File] = true
		categories[finding.Category] = true
	}
	if !produced["a.go"] || !produced["b.go"] {
		t.Fatalf("findings not attributed to both files: %v", produced)
	}
	if len(categories) < 2 {
		t.Fatalf("expected at least two finding sources, got %v", categories)
	}
}
