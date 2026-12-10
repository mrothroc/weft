package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
)

type lossTailEngine struct{ tail func() string }

func (e lossTailEngine) Execute(context.Context, TaskLease, *Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, nil
}
func (e lossTailEngine) OutputTail() string { return e.tail() }

type lossOutputSource struct {
	MockTaskSource
	write func() error
}

func (s *lossOutputSource) ReportOutput(context.Context, string, string) error { return s.write() }
func TestOutputFlushCapturedLossDoesNotWrite(t *testing.T) {
	var lost atomic.Bool
	observed := make(chan struct{}, 1)
	writes := make(chan struct{}, 1)
	guard := lossAuditGuard{check: func() error {
		if lost.Load() {
			select {
			case observed <- struct{}{}:
			default:
			}
			return &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
		}
		return nil
	}}
	engine := lossTailEngine{tail: func() string { lost.Store(true); return "tail" }}
	source := &lossOutputSource{write: func() error { writes <- struct{}{}; return errors.New("write reached") }}
	stop := StartOutputFlushLoop(WithLeaseLossGuard(context.Background(), guard), "token", engine, source, time.Millisecond)
	defer stop()
	select {
	case <-writes:
		t.Fatal("output flush wrote after loss")
	case <-observed:
	case <-time.After(time.Second):
		t.Fatal("output flush did not evaluate loss")
	}
	select {
	case <-writes:
		t.Fatal("output flush wrote after loss")
	default:
	}
}
func TestOutputFlushStopsAfterLeaseRefusal(t *testing.T) {
	var calls atomic.Int32
	invoked := make(chan struct{}, 2)
	engine := lossTailEngine{tail: func() string { return "tail" }}
	source := &lossOutputSource{write: func() error {
		calls.Add(1)
		invoked <- struct{}{}
		return &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	}}
	stop := StartOutputFlushLoop(context.Background(), "token", engine, source, time.Millisecond)
	defer stop()
	select {
	case <-invoked:
	case <-time.After(time.Second):
		t.Fatal("healthy output flush did not write")
	}
	select {
	case <-invoked:
		t.Fatal("output flush retried after lease refusal")
	case <-time.After(30 * time.Millisecond):
	}
	if calls.Load() != 1 {
		t.Fatal("output flush retried after lease refusal")
	}
}
