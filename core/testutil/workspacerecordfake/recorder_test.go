package workspacerecordfake

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

type recorder struct {
	executor.LeaseWorkspaceProvisioner
}

func (p recorder) ScopeManagedLease(executor.LeaseRef, time.Duration, time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	return p, nil
}
func (recorder) RecordWorkspaceRenewal(ctx context.Context, _ *executor.Workspace, _ executor.LeaseRef, _ time.Time) error {
	return ctx.Err()
}
func TestScopedHooksAndCounters(t *testing.T) {
	var refs []executor.LeaseRef
	provider := New(recorder{}, func(ref executor.LeaseRef) Hooks {
		refs = append(refs, ref)
		return Hooks{Before: func(call Call) context.Context {
			if call.Ordinal != 1 {
				t.Errorf("shared ordinal: %d", call.Ordinal)
			}
			ctx, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
			cancel()
			return ctx
		}}
	})
	for _, token := range []string{"first", "second"} {
		ref := executor.LeaseRef{Token: token, Generation: "1"}
		scoped, err := provider.ScopeManagedLease(ref, time.Second, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		p := scoped.(*Provider)
		if err := p.RecordWorkspaceRenewal(t.Context(), nil, ref, time.Now()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if p.Calls() != 1 || p.MaximumConcurrent() != 1 {
			t.Fatal("wrong scoped counters")
		}
	}
	if len(refs) != 2 || refs[0] == refs[1] || provider.Calls() != 0 {
		t.Fatal("acquisition state leaked")
	}
}
