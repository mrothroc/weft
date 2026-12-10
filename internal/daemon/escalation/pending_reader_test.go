package escalation

import (
	"context"
	"errors"
	"testing"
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
