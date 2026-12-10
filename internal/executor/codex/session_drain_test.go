package codex

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

type failedCensus struct{}

func (failedCensus) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, nil
}
func (failedCensus) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, errors.New("fixture unreadable census row")
}

type drainObserver struct {
	evidence execproc.ProcessEvidence
	err      error
}

func (*drainObserver) BeforeStart(context.Context, string) error               { return nil }
func (*drainObserver) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (o *drainObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.evidence = e
	return o.err
}

func TestNativeDrainFailureSurvivesSuccessfulChild(t *testing.T) {
	for _, mode := range []string{"legacy", "plain_invocation", "native"} {
		t.Run(mode, func(t *testing.T) {
			for _, worker := range []bool{false, true} {
				t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
					binary, _ := sessionFake(t, "{\"type\":\"thread.started\",\"thread_id\":\"native-a\"}\n{\"type\":\"turn.completed\"}")
					factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
					if worker {
						factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
					}
					cfg := sessionConfig()
					if mode == "legacy" {
						cfg.Invocation = nil
					}
					if mode == "plain_invocation" {
						cfg.Invocation = &executor.InvocationSettings{}
					}
					adapter, err := factory(cfg)
					if err != nil {
						t.Fatal(err)
					}
					observer := &drainObserver{}
					ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), failedCensus{})
					events, err := adapter.Execute(ctx, t.TempDir(), testQuest())
					if err != nil {
						t.Fatal(err)
					}
					var failed *executor.FailedEvent
					for event := range events {
						if ev, ok := event.(executor.FailedEvent); ok {
							failed = &ev
						}
						if _, ok := event.(executor.CompleteEvent); ok {
							t.Fatal("unconfirmed drain completed")
						}
					}
					if !observer.evidence.Joined || observer.evidence.DrainKnown {
						t.Fatal(observer.evidence)
					}
					if failed == nil || !strings.Contains(failed.Reason, "scope=observed_process_tree") || strings.Contains(failed.Reason, "fixture unreadable") {
						t.Fatalf("original process error lost: %+v", failed)
					}
					var diagnostic *coreexecutor.ExecutionFailureError
					var observation *execproc.ProcessObservationError
					if !errors.As(failed.Err, &diagnostic) || diagnostic.Reason != "PROCESS_DRAIN_UNCONFIRMED" || !errors.As(failed.Err, &observation) {
						t.Fatalf("typed process cause lost: %+v", failed)
					}
				})
			}
		})
	}
}

func TestNativeEvidencePersistenceFailureKeepsCause(t *testing.T) {
	binary, _ := sessionFake(t, "{\"type\":\"thread.started\",\"thread_id\":\"native-a\"}\n{\"type\":\"turn.completed\"}")
	adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(sessionConfig())
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("evidence database refused sentinel")
	observer := &drainObserver{err: cause}
	ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), failedCensus{})
	events, err := adapter.Execute(ctx, t.TempDir(), testQuest())
	if err != nil {
		t.Fatal(err)
	}
	for event := range events {
		if failed, ok := event.(executor.FailedEvent); ok {
			var diagnostic *coreexecutor.ExecutionFailureError
			if !errors.As(failed.Err, &diagnostic) || diagnostic.Reason != "PROCESS_EVIDENCE_PERSIST_FAILED" || !errors.Is(failed.Err, cause) || strings.Contains(failed.Reason, cause.Error()) || !strings.Contains(failed.Reason, "scope=observed_process_tree") {
				t.Fatal("persistence cause lost", failed)
			}
			return
		}
	}
	t.Fatal("missing persistence failure")
}

type confirmedCensus struct{ failedCensus }

func (confirmedCensus) Census(context.Context) ([]execproc.ProcessIdentity, error) { return nil, nil }

func TestPlainConfirmedDrainSucceeds(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			binary, _ := sessionFake(t, "fixture success")
			factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
			if worker {
				factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
			}
			adapter, err := factory(executor.ExecutorConfig{})
			if err != nil {
				t.Fatal(err)
			}
			observer := &drainObserver{}
			ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), confirmedCensus{})
			events, err := adapter.Execute(ctx, t.TempDir(), testQuest())
			if err != nil {
				t.Fatal(err)
			}
			complete := false
			for event := range events {
				if _, ok := event.(executor.CompleteEvent); ok {
					complete = true
				}
				if failed, ok := event.(executor.FailedEvent); ok {
					t.Fatal(failed)
				}
			}
			if !complete || !observer.evidence.Joined || !observer.evidence.DrainKnown {
				t.Fatalf("confirmed child did not complete: %+v", observer.evidence)
			}
		})
	}
}
