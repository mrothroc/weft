//go:build linux || darwin

package stdio

import (
	"context"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
)

type stdioProcessEvidence struct {
	mu     sync.Mutex
	proof  execproc.ProcessEvidence
	starts int
}

func (o *stdioProcessEvidence) BeforeStart(context.Context, string) error { return nil }
func (o *stdioProcessEvidence) Started(context.Context, execproc.ProcessIdentity) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.starts++
	return nil
}
func (o *stdioProcessEvidence) Finished(_ context.Context, proof execproc.ProcessEvidence) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.proof = proof
	return nil
}
func TestStdioObservedChannelClosesAfterOwnedDrain(t *testing.T) {
	for _, cancelRun := range []bool{false, true} {
		name := "normal"
		if cancelRun {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			observer := &stdioProcessEvidence{}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			script := `read request; printf '%s\n' '{"action":"complete","task_id":"fixture","evidence":[]}'`
			if cancelRun {
				script = `read request; sleep 30 & printf '%s\n' '{"action":"progress","task_id":"fixture","percentage":50,"message":"child started"}'; wait`
			}
			events, err := NewStdioExecutor("/bin/sh", "-c", script).Execute(execproc.WithProcessObserver(ctx, observer), "", &executor.Quest{Task: executor.TaskIdentity{ID: "fixture"}})
			if err != nil {
				t.Fatal(err)
			}
			for range events {
				if cancelRun {
					cancel()
				}
			}
			observer.mu.Lock()
			proof, starts := observer.proof, observer.starts
			observer.mu.Unlock()
			if starts != 1 || !proof.Joined || !proof.DrainKnown || proof.Leader.Birth == "" {
				t.Fatalf("stream closed without owned drain: starts=%d proof=%+v", starts, proof)
			}
		})
	}
}
