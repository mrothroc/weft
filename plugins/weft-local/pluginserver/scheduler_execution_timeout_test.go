//go:build unix

package pluginserver

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/procidentity"
)

type schedulerProcessProof struct {
	mu       sync.Mutex
	evidence []execproc.ProcessEvidence
}

func (*schedulerProcessProof) BeforeStart(context.Context, string) error               { return nil }
func (*schedulerProcessProof) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (p *schedulerProcessProof) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	p.mu.Lock()
	p.evidence = append(p.evidence, e)
	p.mu.Unlock()
	return nil
}

type schedulerReadyWriter struct {
	once  sync.Once
	ready chan struct{}
}

func (w *schedulerReadyWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "READY") {
		w.once.Do(func() { close(w.ready) })
	}
	return len(p), nil
}

type schedulerProcessEngine struct {
	binary string
	output io.Writer
}

func (e schedulerProcessEngine) Execute(ctx context.Context, _ executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
	result := execproc.Run(ctx, execproc.Spec{Binary: e.binary, Dir: w.RootDir, StdoutTee: e.output, WaitDelay: time.Second})
	if result.Class != execproc.Success {
		return gate.StageOutput{}, errors.Join(ctx.Err(), result.Err)
	}
	return gate.StageOutput{Data: result.Stdout}, nil
}
func TestSchedulerProducer_ExecutionTimeoutAndCancellation(t *testing.T) {
	for _, mode := range []string{"execution_timeout", "daemon_cancel", "worker_cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "killable execution proof")
			h := newSchedulerHostFixture(t, f)
			timeout := 3 * time.Second
			if mode != "execution_timeout" {
				timeout = 30 * time.Second
			}
			h.deps.BootConfig.ExecutionTimeout = timeout
			if err := h.producer(t).Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			backend, lease := schedulerHostWorker(t, f)
			if lease.Contract.ExecutionTimeout != timeout {
				t.Fatalf("selected timeout lost: %s", lease.Contract.ExecutionTimeout)
			}
			b := &schedulerExecutionBridge{b: backend, lossAck: make(chan error, 1)}
			ready := make(chan struct{})
			path := filepath.Join(t.TempDir(), "engine")
			executortest.WriteFakeEngine(t, path, "#!/bin/sh\ntrap '' TERM INT\nprintf 'READY\\n'\nwhile :; do :; done\n")
			engine := schedulerProcessEngine{binary: path, output: &schedulerReadyWriter{ready: ready}}
			proof := &schedulerProcessProof{}
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx := procidentity.WithExecutionProbe(execproc.WithProcessObserver(parent, proof))
			var attempt *fixtureTimer
			if mode == "execution_timeout" {
				attempt = newFixtureTimer(t, "launch-attempt", timeout)
				ctx = execproc.OwnedTimeoutSourceContext(ctx, attempt.attach(ctx), "launch-attempt")
			}
			done := make(chan error, 1)
			go func() {
				_, err := schedulerRunLease(ctx, schedulerExecutionRunner(t, b, engine, nil, h.root), b, lease)
				done <- err
			}()
			select {
			case <-ready:
				t.Log("native execution child ready")
			case err := <-done:
				t.Fatalf("worker exited before child readiness: %v", err)
			case <-time.After(15 * time.Second):
				cancel()
				<-done
				t.Fatal("child readiness missing")
			}
			f.assertLifecycle(t, task, "in_progress", "host-worker")
			if attempt != nil && !attempt.fire() {
				cancel()
				<-done
				t.Fatal("launch timeout did not arm before native readiness")
			}
			if mode == "daemon_cancel" {
				handled, err := dispatch.NewService(h.deps).CancelSchedulerTask(t.Context(), task)
				if err != nil || !handled {
					cancel()
					<-done
					t.Fatalf("daemon exact cancel: %v %v", handled, err)
				}
			}
			if mode == "worker_cancel" {
				cancel()
			}
			var err error
			select {
			case err = <-done:
			case <-time.After(12 * time.Second):
				cancel()
				<-done
				t.Fatal("owned CLI did not stop and join")
			}
			runErr := err
			t.Logf("native execution joined mode=%s err=%v", mode, err)
			if mode == "execution_timeout" {
				if !errors.Is(err, executor.ErrExecutionTimeout) {
					t.Fatalf("timeout lost typed classification: %T %v", err, err)
				}
				if err = h.producer(t).Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if n, err := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || n != 0 {
					t.Fatalf("accepted timeout did not retire capacity: %d %v", n, err)
				}
				successor := f.createTask(t, "ready after accepted timeout")
				if err = h.producer(t).Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				var next string
				if err = f.store.DB().QueryRow("SELECT task_id FROM task_queue WHERE status='pending'").Scan(&next); err != nil || next != successor {
					t.Fatalf("retired timeout slot not reusable: task=%s err=%v", next, err)
				}
				if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 1 {
					t.Fatalf("successor capacity=%d err=%v", n, e)
				}
			} else {
				if err == nil || errors.Is(err, executor.ErrExecutionTimeout) {
					t.Fatalf("cancellation became timeout/success: %v", err)
				}
				select {
				case e := <-b.lossAck:
					if e != nil {
						rows, readErr := f.store.DB().Query("SELECT status,metadata_json FROM work_sessions WHERE task_id=?", task)
						var sessions []string
						if readErr == nil {
							defer func() {
								if err := rows.Close(); err != nil {
									t.Errorf("close session diagnostic rows: %v", err)
								}
							}()
							for rows.Next() {
								var status, metadata string
								if scanErr := rows.Scan(&status, &metadata); scanErr != nil {
									t.Fatal(scanErr)
								}
								sessions = append(sessions, status+":"+metadata)
							}
						}
						t.Fatalf("loss disposition: %v trace=%v sessions=%v read=%v", e, b.order, sessions, readErr)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("worker loss disposition not acknowledged")
				}
				if mode == "worker_cancel" {
					if _, err = f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), lease.Run.RunID); err != nil {
						t.Fatal(err)
					}
				}
				if err = h.producer(t).Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if mode == "daemon_cancel" {
					f.assertLifecycle(t, task, "cancelled", "")
				} else {
					// AC 9: worker cancellation freezes its loss report before the
					// child joins. That unknown report keeps capacity/claim ownership;
					// the later local census is not a second recovery/terminal report.
					f.assertLifecycle(t, task, "in_progress", "host-worker")
					holds, e := f.store.ListProcessHolds(t.Context())
					if e != nil || len(holds) != 1 || holds[0].Lease != lease.Run.Lease || holds[0].CapacityState != "held" || holds[0].Drain.State != "unknown" {
						t.Fatalf("unknown cancellation lost held acquisition: holds=%+v err=%v", holds, e)
					}
				}
			}
			proof.mu.Lock()
			defer proof.mu.Unlock()
			if len(proof.evidence) != 1 || !proof.evidence[0].Joined || !proof.evidence[0].DrainKnown {
				t.Fatalf("killable CLI lacks positive joined census proof: %+v run error: %v", proof.evidence, runErr)
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			reports := 0
			for _, step := range b.order {
				if step == "complete" || step == "escalate" || strings.HasPrefix(step, "fail:") {
					reports++
				}
			}
			if mode == "daemon_cancel" && !strings.Contains(strings.Join(b.order, ","), "loss:"+string(executor.LeaseLossCancelled)) {
				t.Fatalf("daemon cancellation lost exact cancellation reason: %v", b.order)
			}
			want := 0
			if mode == "execution_timeout" {
				want = 1
			}
			if reports != want {
				t.Fatalf("terminal reports=%d want=%d trace=%v", reports, want, b.order)
			}
			t.Logf("EXECUTION_PROOF mode=%s ready=true joined=true drain_known=true reports=%d typed_timeout=%v", mode, reports, errors.Is(runErr, executor.ErrExecutionTimeout))
		})
	}
}
