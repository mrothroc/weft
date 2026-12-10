//go:build darwin || linux

package singleshot

import (
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

func testCLIProgress(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writes []string
		renews bool
	}{
		{
			name:   "new_evaluation",
			writes: []string{"run=1 seq=3 gate=verification evaluation_attempt=2\n"},
			renews: true,
		},
		{name: "inactivity"},
		{
			name:   "replayed_sequence",
			writes: []string{"run=1 seq=2 gate=verification evaluation_attempt=1\n"},
		},
		{
			name:   "lower_sequence",
			writes: []string{"run=1 seq=1 gate=verification evaluation_attempt=2\n"},
		},
		{
			name:   "engine_output",
			writes: []string{"engine output: run=1 seq=3 gate=verification evaluation_attempt=2\n"},
		},
		{
			name:   "missing_evaluation_attempt",
			writes: []string{"run=1 seq=3 gate=verification type=completion_evidence\n"},
		},
		{
			name:   "missing_gate",
			writes: []string{"run=1 seq=3 evaluation_attempt=2\n"},
		},
		{
			name:   "split_evaluation",
			writes: []string{"run=1 seq=3 gate=verification evalu", "ation_attempt=2\n"},
			renews: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// synctest supplies fake time to both Write and watch, including NewTimer and Reset.
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				p := &cliProgress{lastProgress: time.Now()}
				_, _ = io.WriteString(p, "run=1 seq=2 gate=verification evaluation_attempt=1\n")
				go p.watch(ctx, cancel)
				synctest.Wait()

				halfWindow := cliIdleLimit / 2
				synctest.Sleep(halfWindow)
				for _, chunk := range tc.writes {
					_, _ = io.WriteString(p, chunk)
				}
				synctest.Sleep(halfWindow - time.Nanosecond)
				if cause := context.Cause(ctx); cause != nil {
					t.Fatalf("before the original deadline: cause = %v, want nil", cause)
				}
				synctest.Sleep(time.Nanosecond)
				if tc.renews {
					if cause := context.Cause(ctx); cause != nil {
						t.Fatalf("at the original deadline after renewal: cause = %v, want nil", cause)
					}
					synctest.Sleep(halfWindow - time.Nanosecond)
					if cause := context.Cause(ctx); cause != nil {
						t.Fatalf("before the renewed deadline: cause = %v, want nil", cause)
					}
					synctest.Sleep(time.Nanosecond)
				}
				if cause := context.Cause(ctx); cause != errCLIStalled {
					t.Fatalf("at the idle deadline: cause = %v, want %v", cause, errCLIStalled)
				}
			})
		})
	}
}
