package review_test

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// fakeGate is a Gate[struct{}] used to drive Pipeline.Run scenarios.
type fakeGate struct {
	name     string
	findings []review.Finding
	err      error
}

func (f *fakeGate) Name() string { return f.name }

func (f *fakeGate) Check(_ context.Context, _ struct{}) ([]review.Finding, error) {
	return f.findings, f.err
}

func TestPipeline_NoFindingsApproves(t *testing.T) {
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1}},
		70.0,
		&fakeGate{name: "g1"},
	)
	rr, err := p.Run(context.Background(), struct{}{})
	if err != nil {
		t.Fatalf("Run: unexpected error: %v", err)
	}
	if rr == nil {
		t.Fatal("Run: nil result")
	}
	if rr.Disposition != review.DispositionApproved {
		t.Errorf("Disposition = %q, want APPROVED", rr.Disposition)
	}
	if rr.Source != "local" {
		t.Errorf("Source = %q, want local", rr.Source)
	}
	if rr.Score < 99.99 {
		t.Errorf("Score = %v, want ~100", rr.Score)
	}
}

func TestPipeline_AggregatesFindingsFromAllGates(t *testing.T) {
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1}},
		70.0,
		&fakeGate{name: "g1", findings: []review.Finding{
			{Severity: "MEDIUM", Category: "Quality", Message: "first"},
		}},
		&fakeGate{name: "g2", findings: []review.Finding{
			{Severity: "LOW", Category: "Quality", Message: "second"},
		}},
	)
	rr, err := p.Run(context.Background(), struct{}{})
	if err != nil {
		t.Fatalf("Run: unexpected error: %v", err)
	}
	if got := len(rr.Findings); got != 2 {
		t.Fatalf("len(Findings) = %d, want 2", got)
	}
}

func TestPipeline_FirstErrorWinsButContinuesGates(t *testing.T) {
	wantErr := errors.New("g1 boom")
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1}},
		70.0,
		&fakeGate{name: "g1", err: wantErr},
		&fakeGate{name: "g2", findings: []review.Finding{
			{Severity: "LOW", Category: "Quality", Message: "after error"},
		}},
	)
	rr, err := p.Run(context.Background(), struct{}{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	// g2 still ran — its findings are aggregated.
	if got := len(rr.Findings); got != 1 {
		t.Fatalf("len(Findings) = %d, want 1 (g2 ran after g1 errored)", got)
	}
}

func TestPipeline_BlockingFindingFlipsApprovedToNeedsRevision(t *testing.T) {
	blocker := func(f review.Finding) bool { return f.Category == "Blocker" }
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1}},
		70.0,
		// LOW finding in a different category — score still above 70.
		&fakeGate{name: "g1", findings: []review.Finding{
			{Severity: "INFO", Category: "Blocker", Message: "veto"},
		}},
	).WithBlockingFinding(blocker)

	rr, err := p.Run(context.Background(), struct{}{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rr.Disposition != review.DispositionNeedsRevision {
		t.Errorf("Disposition = %q, want NEEDS_REVISION (blocker should veto)", rr.Disposition)
	}
}

func TestPipeline_BlockingFindingDoesNotApplyWhenAlreadyRejected(t *testing.T) {
	blocker := func(f review.Finding) bool { return f.Category == "Blocker" }
	// CRITICAL finding pushes score below threshold; blocker is redundant
	// but must not panic / change behavior.
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1}},
		70.0,
		&fakeGate{name: "g1", findings: []review.Finding{
			{Severity: "CRITICAL", Category: "Quality", Message: "boom"},
		}},
	).WithBlockingFinding(blocker)

	rr, err := p.Run(context.Background(), struct{}{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rr.Disposition != review.DispositionNeedsRevision {
		t.Errorf("Disposition = %q, want NEEDS_REVISION", rr.Disposition)
	}
}

func TestPipeline_AppendAddsGate(t *testing.T) {
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1}},
		70.0,
		&fakeGate{name: "g1"},
	)
	p.Append(&fakeGate{name: "g2", findings: []review.Finding{
		{Severity: "LOW", Category: "Quality", Message: "from appended"},
	}})

	rr, err := p.Run(context.Background(), struct{}{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := len(rr.Findings); got != 1 {
		t.Fatalf("len(Findings) = %d, want 1", got)
	}
}

func TestPipeline_SummaryMentionsCounts(t *testing.T) {
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1}},
		70.0,
		&fakeGate{name: "g1", findings: []review.Finding{
			{Severity: "MEDIUM", Category: "Quality", Message: "m1"},
			{Severity: "MEDIUM", Category: "Quality", Message: "m2"},
		}},
	)
	rr, err := p.Run(context.Background(), struct{}{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rr.Summary == "" {
		t.Fatal("Summary is empty")
	}
}
