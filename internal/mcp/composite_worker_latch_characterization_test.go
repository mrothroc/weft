package mcp_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestCompositeWorkerLister_RestartLatchRejectsPartialRows(t *testing.T) {
	workers := []mcp.WorkerInfo{{WorkerID: "local-worker", Source: mcp.SourceLocal}}
	latch := characterizationRestartError()
	good := staticWorkerLister{workers: workers}
	failed := staticWorkerLister{err: latch}
	for name, members := range map[string][]mcp.WorkerLister{
		"rows-first": {good, failed}, "latch-first": {failed, good},
	} {
		for _, strict := range []bool{false, true} {
			mode := "non-strict"
			lister := mcp.NewCompositeWorkerLister(members...)
			if strict {
				mode = "strict"
				lister = mcp.NewStrictCompositeWorkerLister(members...)
			}
			t.Run(name+"/"+mode, func(t *testing.T) {
				rows, err := lister.ListRows(context.Background())
				if len(rows) != 0 || !plugin.IsDaemonRestartRequired(err) || !errors.Is(err, latch) {
					t.Fatalf("ListRows = %v, %v; restart latch must refuse partial rows", rows, err)
				}
				got, err := lister.ListWorkers(context.Background())
				if len(got) != 0 || !plugin.IsDaemonRestartRequired(err) || !errors.Is(err, latch) {
					t.Fatalf("ListWorkers = %v, %v; restart latch must refuse partial workers", got, err)
				}
				snapshot := mcp.NewWorkerLaneSnapshotter(lister, 0).Snapshot(context.Background())
				if !snapshot.Empty() || !strings.Contains(snapshot.BindingError, latch.Error()) {
					t.Fatalf("snapshot = %+v; want empty lanes with restart latch in BindingError", snapshot)
				}
			})
		}
	}
}

func TestCompositeWorkerLister_RestartLatchWinsOverTransient(t *testing.T) {
	transient := errors.New("temporary worker list failure")
	latch := characterizationRestartError()
	for order, members := range map[string][]mcp.WorkerLister{
		"transient-first": {staticWorkerLister{err: transient}, staticWorkerLister{err: latch}},
		"latch-first":     {staticWorkerLister{err: latch}, staticWorkerLister{err: transient}},
	} {
		for _, strict := range []bool{false, true} {
			mode := "non-strict"
			lister := mcp.NewCompositeWorkerLister(members...)
			if strict {
				mode = "strict"
				lister = mcp.NewStrictCompositeWorkerLister(members...)
			}
			t.Run(order+"/"+mode, func(t *testing.T) {
				rows, err := lister.ListRows(context.Background())
				if len(rows) != 0 || !plugin.IsDaemonRestartRequired(err) || !errors.Is(err, latch) {
					t.Fatalf("ListRows = %v, %v; restart latch must win over transient errors", rows, err)
				}
				workers, err := lister.ListWorkers(context.Background())
				if len(workers) != 0 || !plugin.IsDaemonRestartRequired(err) || !errors.Is(err, latch) {
					t.Fatalf("ListWorkers = %v, %v; restart latch must win over transient errors", workers, err)
				}
			})
		}
	}
}

func TestCompositeWorkerLister_TransientOnlyBehavior(t *testing.T) {
	first := errors.New("first transient")
	second := errors.New("second transient")
	workers := []mcp.WorkerInfo{{WorkerID: "local-worker", Source: mcp.SourceLocal}}
	for _, strict := range []bool{false, true} {
		for _, withRows := range []bool{false, true} {
			name := "non-strict/no-rows"
			if strict {
				name = "strict/no-rows"
			}
			members := []mcp.WorkerLister{staticWorkerLister{err: first}, staticWorkerLister{err: second}}
			if withRows {
				name += "/with-rows"
				members = append(members, staticWorkerLister{workers: workers})
			}
			lister := mcp.NewCompositeWorkerLister(members...)
			if strict {
				lister = mcp.NewStrictCompositeWorkerLister(members...)
			}
			t.Run(name, func(t *testing.T) {
				got, err := lister.ListWorkers(context.Background())
				if !strict && withRows {
					if err != nil || !reflect.DeepEqual(got, workers) {
						t.Fatalf("partial workers = %v, %v; want workers and nil error", got, err)
					}
				} else if len(got) != 0 || !errors.Is(err, first) || errors.Is(err, second) {
					t.Fatalf("workers = %v, %v; want first transient error and no workers", got, err)
				}
			})
		}
	}
}

func TestRedispatch_RestartLatchSurfacesDirectly(t *testing.T) {
	latch := characterizationRestartError()
	h := newRedispatchHarnessWithRoot(t, &fakeConsumerLiveness{err: latch}, t.TempDir())
	result := h.callRedispatch()
	if !result.IsError {
		t.Fatal("redispatch with restart latch succeeded; want latch refusal")
	}
	msg := daemonResultText(t, result)
	if msg != latch.Error() {
		t.Errorf("refusal = %q; want exact restart latch %q", msg, latch.Error())
	}
	if h.lifecycle.reopenCalls != 0 || h.submit.calls != 0 {
		t.Errorf("reopen=%d submit=%d, want no writes on refusal", h.lifecycle.reopenCalls, h.submit.calls)
	}
	assertNoSessionOpened(t, h)
}
