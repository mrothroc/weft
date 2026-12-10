package mcp_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

func characterizationRestartError() error {
	return fmt.Errorf("routed call: %w", &plugin.DaemonBindingsChangedError{
		Surface: "daemon", OldOwner: "owner-before", NewOwner: "owner-after", Reason: "component owner changed",
	})
}

func TestWorkerLaneCache_RestartLatchDropsStaleWorkers(t *testing.T) {
	for name, failure := range map[string]error{
		"restart-required": characterizationRestartError(),
		"transient":        errors.New("temporary provider failure"),
	} {
		t.Run(name, func(t *testing.T) {
			lister := &countingLister{workers: []mcp.WorkerInfo{{WorkerID: "owner-before-worker", Source: mcp.SourceRemote, Status: "online"}}}
			cache := mcp.NewWorkerLaneSnapshotter(lister, time.Nanosecond)
			before := cache.Snapshot(context.Background())
			if before.RemoteOnline != 1 || before.BindingError != "" {
				t.Fatalf("initial snapshot = %+v, want one remote worker", before)
			}
			lister.err = failure
			time.Sleep(time.Millisecond)
			for read := 0; read < 2; read++ {
				got := cache.Snapshot(context.Background())
				if name == "restart-required" {
					if !got.Empty() || got.BindingError != failure.Error() {
						t.Fatalf("read %d: restart latch must clear stale workers and surface BindingError; got %+v", read, got)
					}
				} else if !reflect.DeepEqual(got, before) {
					t.Fatalf("transient read %d = %+v, want last good snapshot %+v", read, got, before)
				}
			}
			wantCalls := 3
			if name == "restart-required" {
				wantCalls = 2
				lister.err = nil
				if got := cache.Snapshot(context.Background()); !got.Empty() || got.BindingError != failure.Error() {
					t.Fatalf("restart latch must persist even if provider recovers; got %+v", got)
				}
			}
			if lister.calls != wantCalls {
				t.Fatalf("lister calls = %d, want %d", lister.calls, wantCalls)
			}
		})
	}
}

func TestWorkerLiveness_RoutedRestartLatchIsReturned(t *testing.T) {
	for name, failure := range map[string]error{
		"restart-required": characterizationRestartError(),
		"transient":        errors.New("temporary provider failure"),
	} {
		t.Run(name, func(t *testing.T) {
			client := &fakeConsumerLiveness{err: failure}
			reader := consumerliveness.NewReader(livenessReadRoot, client, consumerliveness.Policy{}, nil)
			report, err := reader.Read(context.Background())
			if name == "restart-required" {
				if !errors.Is(err, failure) || report.State != "" || report.DispatchAdmitted {
					t.Fatalf("restart latch must return original error, not unavailable; report=%+v error=%v", report, err)
				}
			} else if err != nil || report.State != consumerliveness.StateUnavailable || report.DispatchAdmitted || !strings.Contains(report.Detail, failure.Error()) {
				t.Fatalf("transient report = %+v, error = %v; want unavailable with nil error", report, err)
			}
			if client.calls != 1 || client.askedFor != livenessReadRoot {
				t.Fatalf("pulse client calls = %d, root = %q; want one routed read", client.calls, client.askedFor)
			}
		})
	}
}

func TestWorkerLiveness_HandlerReturnsLatchToolError(t *testing.T) {
	failure := characterizationRestartError()
	var surfaces []string
	reader := consumerliveness.NewReader(livenessReadRoot, &fakeConsumerLiveness{err: failure}, consumerliveness.Policy{}, func(surface string) error {
		surfaces = append(surfaces, surface)
		return nil
	})
	tool := mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{}, reader)
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": "liveness"}
	result, err := tool.Handle(context.Background(), req)
	if err != nil || result == nil || !result.IsError || !strings.Contains(daemonResultText(t, result), failure.Error()) {
		t.Fatalf("restart latch handler must return a tool error result; result=%+v error=%v", result, err)
	}
	if !reflect.DeepEqual(surfaces, []string{"worker liveness"}) {
		t.Fatalf("validation surfaces = %v; reader should validate once", surfaces)
	}
}

func TestDaemonQueueRefusal_NamesOwner(t *testing.T) {
	for _, tc := range []struct {
		name     string
		liveness consumerliveness.Client
		owner    string
	}{
		{"named-owner", consumerliveness.NewProtocolClient(nil, func() string { return "queue-provider" }), "queue-provider"},
		{"no-owner", nil, "none configured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := mcp.NewDaemonToolWithDeps(newTestRegistry(t, nil), mcp.DaemonToolDeps{ConsumerLiveness: tc.liveness})
			for _, action := range []string{"cancel", "requeue"} {
				t.Run(action, func(t *testing.T) {
					result := callDaemonTool(t, tool, map[string]any{"action": action, "task_id": "queue-item"})
					want := fmt.Sprintf("%s unavailable: daemon owner %s does not provide queue administration", action, tc.owner)
					if !result.IsError || daemonResultText(t, result) != want {
						t.Fatalf("%s refusal = %+v; want tool error %q", action, result, want)
					}
				})
			}
		})
	}
}
