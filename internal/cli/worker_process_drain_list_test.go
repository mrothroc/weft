package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/worker/roster"
	"wefthq.dev/weft/internal/worker/runtimeregistry"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

type drainListingTransport struct {
	fakeDaemonTransport
	old           bool
	optedResponse json.RawMessage
}

func (f *drainListingTransport) Send(ctx context.Context, request *plugin.Request) (*plugin.Response, error) {
	if f.old {
		var closed struct{}
		if err := jsonstrict.Decode(request.Params, &closed); err != nil {
			return &plugin.Response{Error: public.ErrorWithKind(public.CodeInvalidParams, "raw-secret-decode-canary", "strict_json_upgrade_required")}, nil
		}
	}
	if f.optedResponse != nil && string(request.Params) == `{"include_process_drains":true}` {
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: request.RequestID, Result: f.optedResponse}, nil
	}
	return f.fakeDaemonTransport.Send(ctx, request)
}
func withDrainListingRouter(t *testing.T, declared, old bool) *drainListingTransport {
	t.Helper()
	now := time.Now().UTC()
	raw, _ := json.Marshal(host.WorkerListResult{Workers: []host.WorkerListItem{}, ObservedAt: &now})
	if old {
		raw = []byte(`{"workers":[]}`)
	}
	transport := &drainListingTransport{old: old, fakeDaemonTransport: fakeDaemonTransport{responses: map[string]json.RawMessage{host.MethodWorkerList: raw}}}
	prior := newOneShotDaemonRouter
	t.Cleanup(func() { newOneShotDaemonRouter = prior })
	newOneShotDaemonRouter = func(_, _, _ string) (*plugin.ComponentRouter, func(), error) {
		pm := plugin.NewPluginManager()
		caps := []plugin.CapabilityDecl{}
		if declared {
			caps = append(caps, plugin.CapabilityDecl{Name: public.CapabilityProcessDrainHold})
		}
		pm.InsertTestPlugin("provider", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: caps}})}, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: transport})
		return plugin.NewComponentRouter(pm), func() { _ = pm.Close() }, nil
	}
	return transport
}
func TestProcessDrainListingOldStrictProviderAndPlainNull(t *testing.T) {
	transport := withDrainListingRouter(t, false, true)
	if _, err := routeProcessDrainWorkerList(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := string(transport.captured[0].params); got != "null" {
		t.Fatalf("plain listing changed: %q", got)
	}
	_, err := routeProcessDrainWorkerList(t.Context(), true)
	var unsupported *ProcessDrainListingUnsupportedError
	if !errors.As(err, &unsupported) || err.Error() != "provider provider does not support process-drain listing" {
		t.Fatalf("not typed unsupported: %v", err)
	}
	if len(transport.captured) != 1 {
		t.Fatal("undeclared provider was probed")
	}
}
func TestProcessDrainListingStrictRefusalHasNoWeakerRetry(t *testing.T) {
	transport := withDrainListingRouter(t, true, true)
	_, err := routeProcessDrainWorkerList(t.Context(), true)
	var unsupported *ProcessDrainListingUnsupportedError
	if !errors.As(err, &unsupported) || strings.Contains(err.Error(), "raw-secret-decode-canary") {
		t.Fatalf("raw/incorrect refusal: %v", err)
	}
	if len(transport.captured) != 0 {
		t.Fatal("strict refusal retried as plain listing")
	}
	oldDeclared, oldFleet := processDrainListingAdvertised, workerFleetAdvertised
	t.Cleanup(func() { processDrainListingAdvertised, workerFleetAdvertised = oldDeclared, oldFleet })
	processDrainListingAdvertised = func() bool { return true }
	workerFleetAdvertised = func() bool { return false }
	out, _, err := executeProcessDrainList(t, true)
	if !errors.As(err, &unsupported) || out != "" || len(transport.captured) != 0 {
		t.Fatalf("declared provider refusal changed during listing: stdout=%q, err=%v, calls=%d", out, err, len(transport.captured))
	}
}
func TestProcessDrainListingOptIn(t *testing.T) {
	transport := withDrainListingRouter(t, true, false)
	if _, err := routeProcessDrainWorkerList(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if got := string(transport.captured[0].params); got != `{"include_process_drains":true}` {
		t.Fatalf("incorrect opt in %s", got)
	}
}

func TestProcessDrainListingKeepsOrphansAgeAndLocalLegacyMarker(t *testing.T) {
	now := time.Now().UTC()
	held := now.Add(-time.Minute)
	provider := host.WorkerListResult{ObservedAt: &now, Workers: []host.WorkerListItem{{WorkerID: "dead-worker", ProcessDrainMode: "hold_v1", ProcessDrains: []public.WorkerProcessDrainStatus{{Provider: "provider", TaskID: "task", ExecutionID: "execution", LeaseID: "fingerprint", State: "held_unknown", ObservedAt: held, HeldAt: &held, Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}}}}}
	marker := &public.WorkerProcessDrainStatus{Provider: "old-provider", TaskID: "task", ExecutionID: "prior", LeaseID: "public-fingerprint", State: "legacy_unproven_settle", ObservedAt: held, Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	result := normalizeProcessDrainListing([]runtimeregistry.Entry{{WorkerID: "local-worker", LastProcessDrain: marker}}, provider)
	if len(result.Workers) != 2 || result.Workers[1].ProcessDrainMode != "legacy_unproven" || len(result.Workers[1].ProcessDrains) != 1 {
		t.Fatal("orphan or concrete legacy marker lost")
	}
	var output bytes.Buffer
	if err := renderProcessDrainListing(&output, result); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"dead-worker", "age=1m0s", "held_unknown", "legacy_unproven_settle", "public-fingerprint", "\"evidence\":[]"} {
		if !strings.Contains(output.String(), part) {
			t.Fatalf("listing lost %s: %s", part, &output)
		}
	}
}

func TestProcessDrainListingDiagnosticsAreVisibleAndSafe(t *testing.T) {
	tr := withDrainListingRouter(t, true, false)
	now := time.Now().UTC()
	held := now.Add(-time.Minute)
	good := public.WorkerProcessDrainStatus{Provider: "provider", TaskID: "task", ExecutionCorrelation: "unavailable", HoldID: "hold", HoldRevision: 1, LeaseID: strings.Repeat("a", 64), State: "held_unknown", ObservedAt: held, HeldAt: &held, Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	valid, _ := json.Marshal(good)
	tr.responses[host.MethodWorkerList] = json.RawMessage(fmt.Sprintf(`{"workers":[{"worker_id":"orphan","process_drain_mode":"hold_v1","process_drains":[{"provider":"forged-provider-secret","state":"held_unknown","token":"raw-token-secret"},%s]}],"observed_at":%q}`, valid, now.Format(time.RFC3339Nano)))
	oldDeclared, oldFleet := processDrainListingAdvertised, workerFleetAdvertised
	processDrainListingAdvertised = func() bool { return true }
	workerFleetAdvertised = func() bool { return false }
	t.Cleanup(func() { processDrainListingAdvertised = oldDeclared; workerFleetAdvertised = oldFleet })
	for _, jsonMode := range []bool{false, true} {
		out, diagnostic, err := executeProcessDrainList(t, jsonMode)
		if err != nil {
			t.Fatal(err)
		}
		if diagnostic != "WARN process-drain listing provider=provider worker_index=0 entry_index=0 code=invalid_process_drain_entry\n" {
			t.Fatalf("unsafe/incomplete diagnostic: %s", diagnostic)
		}
		if strings.Contains(out+diagnostic, "secret") {
			t.Fatal("bad entry leaked into presentation")
		}
		if !strings.Contains(out, "hold") || !strings.Contains(out, "orphan") {
			t.Fatal("valid neighbor/orphan hidden")
		}
		if jsonMode {
			var r host.WorkerListResult
			if json.Unmarshal([]byte(out), &r) != nil {
				t.Fatal("invalid JSON output")
			}
			entries := r.Workers[0].ProcessDrains
			if len(entries) != 2 || entries[0].State != "invalid_entry" || entries[0].Provider != "provider" || entries[0].EntryIndex == nil || *entries[0].EntryIndex != 0 || entries[0].HoldID != "" || entries[1].HoldID != "hold" {
				t.Fatal("diagnostic authority or sibling lost")
			}
		} else if !strings.Contains(out, "invalid process-drain entry; hold inventory incomplete") || !strings.Contains(out, "age=1m0s") {
			t.Fatal("text hid inventory failure or age")
		}
	}
}

// Direct command-body callers do not receive Cobra ExecuteC's context default.
// A real command's context, including cancellation/deadline and values, must
// still reach BOTH roster reads without being replaced by a detached context.
func TestWorkerListRosterThreadsCommandContext(t *testing.T) {
	for _, supplied := range []bool{false, true} {
		t.Run(fmt.Sprint(supplied), func(t *testing.T) {
			runtimeRoot := t.TempDir()
			if err := os.Chmod(runtimeRoot, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WEFT_RUNTIME_DIR", runtimeRoot)
			oldFleetGate, oldFleet, oldDrainGate, oldDrain := workerFleetAdvertised, fleetRosterProvider, processDrainListingAdvertised, processDrainWorkerList
			t.Cleanup(func() {
				workerFleetAdvertised, fleetRosterProvider, processDrainListingAdvertised, processDrainWorkerList = oldFleetGate, oldFleet, oldDrainGate, oldDrain
			})
			cmd := &cobra.Command{}
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			type contextKey struct{}
			var want context.Context
			if supplied {
				ctx, cancel := context.WithDeadline(context.WithValue(t.Context(), contextKey{}, "command-value"), time.Now().Add(time.Minute))
				cancel()
				want = ctx
				cmd.SetContext(ctx)
			}
			var calls int
			check := func(ctx context.Context) {
				t.Helper()
				calls++
				if ctx == nil {
					t.Error("nil command context reached roster provider")
					return
				}
				if supplied {
					if ctx != want || ctx.Value(contextKey{}) != "command-value" || !errors.Is(ctx.Err(), context.Canceled) {
						t.Error("command context was detached or replaced")
					}
					if got, ok := ctx.Deadline(); !ok {
						t.Error("command deadline lost")
					} else if expected, _ := want.Deadline(); got != expected {
						t.Error("command deadline changed")
					}
				} else if ctx != cmd.Context() {
					t.Error("command context was not initialized at command boundary")
				}
			}
			workerFleetAdvertised = func() bool { return true }
			fleetRosterProvider = func(ctx context.Context) ([]roster.Row, error) { check(ctx); return nil, nil }
			processDrainListingAdvertised = func() bool { return true }
			processDrainWorkerList = func(ctx context.Context) (host.WorkerListResult, error) {
				check(ctx)
				if supplied {
					return host.WorkerListResult{}, ctx.Err()
				}
				return host.WorkerListResult{}, nil
			}
			err := runWorkerListRoster(cmd, false, testRuntimeInputs())
			if supplied && !errors.Is(err, context.Canceled) || !supplied && err != nil {
				t.Fatalf("wrong command result: %v", err)
			}
			if calls != 2 {
				t.Fatalf("expected both roster providers, got %d", calls)
			}
		})
	}
}
