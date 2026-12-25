package worker

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestTerminalPhaseBoundedByLeaseAndParentDeadline(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		parent, lease, limit time.Duration
	}{
		{"lease", 30, 2, 2}, {"parent", 3, 30, 3}, {"phase", 30, 30, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, cancel := context.WithTimeout(t.Context(), tc.parent*time.Second)
				defer cancel()
				h := newLeaseHandle(parent, executor.LeaseBinding{}, nil, nil)
				defer h.Retire()
				start := time.Now()
				h.authorityDeadline = start.Add(tc.lease * time.Second)
				source := &phaseStallSource{}
				f := executor.NewRunFinalizer(h.Context(), executor.RunFinalizerConfig{Admission: h, Source: guardTaskSource(source, h)})
				r := executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportComplete}, Entry: &executor.TerminalEntry{}, Progress: &executor.TerminalProgress{}}
				ctx, err := f.Prepare(h.Context(), r)
				if err != nil {
					t.Fatal(err)
				}
				if d, ok := ctx.Deadline(); !ok || d.Sub(start) != tc.limit*time.Second {
					t.Fatalf("phase deadline %v", d)
				}
				if tc.limit == 15 {
					time.Sleep(12 * time.Second)
				}
				err = f.Finalize(ctx, r)
				if err == nil || !source.called || time.Since(start) != tc.limit*time.Second || f.Receipt().Confirmed {
					t.Fatalf("elapsed=%s err=%v receipt=%+v", time.Since(start), err, f.Receipt())
				}
			})
		})
	}
}

type phaseStallSource struct {
	executor.TaskSource
	called bool
}

func (s *phaseStallSource) Complete(ctx context.Context, _ string, _ executor.RunResult) error {
	s.called = true
	<-ctx.Done()
	return ctx.Err()
}
