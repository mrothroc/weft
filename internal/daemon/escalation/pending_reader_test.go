package escalation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type pendingRows func(context.Context) ([]*Escalation, error)

func (f pendingRows) ListPendingEscalations(ctx context.Context) ([]*Escalation, error) {
	return f(ctx)
}

type inboxRestart struct{}

func (inboxRestart) Error() string               { return "restart required" }
func (inboxRestart) DaemonRestartRequired() bool { return true }

func TestPendingReaderRestartLatch(t *testing.T) {
	for _, where := range []string{"before read", "after read", "title", "ordinary title error"} {
		t.Run(where, func(t *testing.T) {
			restart := inboxRestart{}
			changed := where == "before read"
			reads := 0
			provider := pendingRows(func(context.Context) ([]*Escalation, error) {
				reads++
				if where == "after read" {
					changed = true
				}
				return []*Escalation{{ID: "decision", TaskID: "opaque-reference"}}, nil
			})
			reader := NewPendingReader(provider, func(context.Context, string) (string, error) {
				if where == "title" {
					return "", restart
				}
				return "", errors.New("title unavailable")
			}, func(string) error {
				if changed {
					return restart
				}
				return nil
			})
			report, err := reader.Read(t.Context())
			if where == "ordinary title error" {
				if err != nil || report.Count != 1 || report.Escalations[0].Title != "" {
					t.Fatalf("ordinary enrichment failure lost the inbox: %+v %v", report, err)
				}
				return
			}
			if !errors.Is(err, restart) || report.Count != 0 || report.Escalations != nil {
				t.Fatalf("read escaped the restart latch: %+v %v", report, err)
			}
			if where == "before read" && reads != 0 {
				t.Fatalf("stale binding reached the inbox: %d read(s)", reads)
			}
			legacy, err := reader.ReadLegacy(t.Context())
			if err != nil || legacy.Count != 1 || legacy.Escalations[0].Title != "" {
				t.Fatalf("legacy read changed: %+v %v", legacy, err)
			}
		})
	}
}

// parkEvidenceJSON serializes a real ParkEvidence the way capturePark does and
// asserts the decoder accepts it, so the projection fixture can never be
// hand-written JSON that ParseParkEvidence would reject.
func parkEvidenceJSON(t *testing.T, runID, placement string) string {
	t.Helper()
	evidence := executor.ParkEvidence{
		Version:          1,
		RunID:            runID,
		Placement:        placement,
		Attempt:          1,
		Generation:       "gen-" + runID,
		ExecutionID:      "exec-" + runID,
		DefinitionSHA256: strings.Repeat("a", 64),
		Mode:             executor.ExecutionLegacy,
		BaseCommit:       strings.Repeat("b", 40),
		CommonSHA256:     strings.Repeat("c", 64),
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatalf("marshal park evidence: %v", err)
	}
	if _, err := executor.ParseParkEvidence(string(raw)); err != nil {
		t.Fatalf("fixture park evidence is not canonical: %v", err)
	}
	return string(raw)
}

// TestPendingReaderParkProjection pins the projection: placement and run id
// come from the decoded park evidence, parked head from lease_head, the legacy
// row renders every new field empty, and age comes from the injected clock.
func TestPendingReaderParkProjection(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	provider := pendingRows(func(context.Context) ([]*Escalation, error) {
		return []*Escalation{
			{
				ID: "adhoc", TaskID: "task-adhoc", Question: "Proceed?",
				CreatedAt: time.Date(2026, 12, 15, 9, 55, 0, 0, time.UTC),
				Metadata: map[string]string{
					executor.ParkEvidenceKey: parkEvidenceJSON(t, "run-adhoc", "adhoc"),
					"lease_head":             strings.Repeat("d", 40),
				},
			},
			{
				ID: "pool", TaskID: "task-pool", Question: "Pool?",
				CreatedAt: time.Date(2026, 12, 15, 11, 30, 0, 0, time.UTC),
				Metadata: map[string]string{
					executor.ParkEvidenceKey: parkEvidenceJSON(t, "run-pool", "pool"),
					"lease_head":             strings.Repeat("e", 40),
				},
			},
			{
				ID: "legacy", TaskID: "task-legacy", Question: "Legacy?",
				CreatedAt: time.Date(2026, 12, 15, 11, 59, 30, 0, time.UTC),
				Metadata:  map[string]string{"engine": "legacy-engine"},
			},
		}, nil
	})
	reader := NewPendingReader(provider, nil, nil)
	reader.Now = func() time.Time { return now }
	report, err := reader.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Count != 3 {
		t.Fatalf("count = %d", report.Count)
	}
	adhoc := report.Escalations[0]
	if adhoc.Placement != "adhoc" || adhoc.RunID != "run-adhoc" || adhoc.ParkedHead != strings.Repeat("d", 40) || adhoc.AgeSeconds != 7500 {
		t.Fatalf("adhoc projection = %+v", adhoc)
	}
	pool := report.Escalations[1]
	if pool.Placement != "pool" || pool.RunID != "run-pool" || pool.ParkedHead != strings.Repeat("e", 40) || pool.AgeSeconds != 1800 {
		t.Fatalf("pool projection = %+v", pool)
	}
	legacy := report.Escalations[2]
	if legacy.Placement != "" || legacy.RunID != "" || legacy.ParkedHead != "" || legacy.AgeSeconds != 30 {
		t.Fatalf("legacy projection = %+v", legacy)
	}
}

// TestPendingReaderRunIDFallsBackToMetadata proves the run id falls back to the
// metadata run_id only when the park evidence is absent or unrecoverable.
func TestPendingReaderRunIDFallsBackToMetadata(t *testing.T) {
	provider := pendingRows(func(context.Context) ([]*Escalation, error) {
		return []*Escalation{
			{ID: "no-evidence", TaskID: "t1", Metadata: map[string]string{"run_id": "run-meta"}},
			{ID: "bad-evidence", TaskID: "t2", Metadata: map[string]string{executor.ParkEvidenceKey: "not-json", "run_id": "run-meta-2"}},
		}, nil
	})
	report, err := NewPendingReader(provider, nil, nil).Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Escalations[0].RunID != "run-meta" || report.Escalations[0].Placement != "" {
		t.Fatalf("absent evidence fallback = %+v", report.Escalations[0])
	}
	if report.Escalations[1].RunID != "run-meta-2" || report.Escalations[1].Placement != "" {
		t.Fatalf("invalid evidence fallback = %+v", report.Escalations[1])
	}
}

// TestPendingReaderAgeOmittedForUnknownOrFutureCreation pins that a zero or
// future created_at yields no age instead of a negative or epoch-sized value.
func TestPendingReaderAgeOmittedForUnknownOrFutureCreation(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	provider := pendingRows(func(context.Context) ([]*Escalation, error) {
		return []*Escalation{
			{ID: "zero", TaskID: "t1"},
			{ID: "future", TaskID: "t2", CreatedAt: now.Add(time.Minute)},
			{ID: "past", TaskID: "t3", CreatedAt: now.Add(-90 * time.Second)},
		}, nil
	})
	reader := NewPendingReader(provider, nil, nil)
	reader.Now = func() time.Time { return now }
	report, err := reader.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Escalations[0].AgeSeconds; got != 0 {
		t.Fatalf("zero created_at age = %d, want 0 (omitted)", got)
	}
	if got := report.Escalations[1].AgeSeconds; got != 0 {
		t.Fatalf("future created_at age = %d, want 0 (omitted)", got)
	}
	if got := report.Escalations[2].AgeSeconds; got != 90 {
		t.Fatalf("past created_at age = %d, want 90", got)
	}
}
