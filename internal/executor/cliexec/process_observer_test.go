//go:build linux || darwin

package cliexec

import (
	"context"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
)

type cliObservedEvidence struct {
	proof  execproc.ProcessEvidence
	starts int
}

func (o *cliObservedEvidence) BeforeStart(context.Context, string) error             { o.starts++; return nil }
func (*cliObservedEvidence) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (o *cliObservedEvidence) Finished(_ context.Context, p execproc.ProcessEvidence) error {
	o.proof = p
	return nil
}
func TestCLIObservedRunUsesHostProbe(t *testing.T) {
	observer := &cliObservedEvidence{}
	got := Run(execproc.WithProcessObserver(t.Context(), observer), Invocation{Binary: "/bin/sh", Args: []string{"-c", "sleep 0.05; printf observed"}, Timeout: time.Second})
	if observer.starts != 1 {
		t.Fatalf("engine observer used for metadata preparation: %d starts", observer.starts)
	}
	if got.Class != execproc.Success || got.Stdout != "observed" || !observer.proof.Joined || !observer.proof.DrainKnown || observer.proof.Leader.Birth == "" {
		t.Fatalf("host probe/drain missing: result=%+v proof=%+v", got, observer.proof)
	}
}
