package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type workerPollFunc func(context.Context) (*executor.TaskLease, error)

func (poll workerPollFunc) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	return poll(ctx)
}

func TestWorkerPollsRefuseClaimsUntilRestartAfterDaemonOwnerChanges(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	newProvider := func(name, source string) (*plugin.ManagedPlugin, *fakeDaemonTransport) {
		wire := &fakeDaemonTransport{responses: map[string]json.RawMessage{
			daemonproto.MethodWorkerRegister: json.RawMessage(`{"accepted":true}`),
			public.MethodWorkerLease:         json.RawMessage(`{}`),
		}}
		return &plugin.ManagedPlugin{
			Discovered: plugin.DiscoveredPlugin{Source: source, Manifest: &plugin.Manifest{
				Name: name, Transport: "stdio",
				Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {
					Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery}},
				}}),
			}},
			Transport: wire, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true},
		}, wire
	}
	snapshot := coreplugin.NewConfigSnapshot(nil, nil)
	reconcile := func(pm *plugin.PluginManager) {
		t.Helper()
		if _, err := pm.Reconcile(snapshot); err != nil {
			t.Fatal(err)
		}
	}
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	previous, previousWire := newProvider("previous-owner", plugin.SourceUser)
	replacement, replacementWire := newProvider("replacement-owner", plugin.SourceProject)
	pm.InsertTestPlugin(previous.Discovered.Manifest.Name, previous)
	reconcile(pm)
	leaser, reporter, lifecycle := newPluginWorkerBackend(workerDaemonRouter(pm))

	run := wireRun("fixture-token")
	grant, err := json.Marshal(public.WorkerLeaseResult{
		TaskID: "pending-task", LeaseToken: run.Lease.Token, LeaseGeneration: run.Lease.Generation,
		LeaseTimeout: time.Minute, ExecutionID: "fixture-execution", Run: run, RunContractVersion: 1,
		ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	identity := coreworker.WorkerIdentity{WorkerID: "fixture-worker", MaxParallel: 1}
	var polls int
	var latched error
	poll := workerPollFunc(func(ctx context.Context) (*executor.TaskLease, error) {
		polls++
		lease, err := leaser.LeaseTask(ctx)
		if polls == 1 {
			if lease != nil || !errors.Is(err, executor.ErrNoTasks) {
				t.Fatalf("initial poll should reach the previous owner and find an empty queue, got %v, %v", lease, err)
			}
			// Make work available and publish a higher-priority owner after the
			// running worker's first poll, before its next natural retry.
			previousWire.responses[public.MethodWorkerLease] = grant
			replacementWire.responses[public.MethodWorkerLease] = grant
			pm.InsertTestPlugin(replacement.Discovered.Manifest.Name, replacement)
			reconcile(pm)
			if owner, _ := pm.OwnerForComponent("daemon"); owner != replacement.Discovered.Manifest.Name {
				t.Fatalf("ownership refresh selected %q", owner)
			}
			return nil, err
		}
		var change *plugin.DaemonBindingsChangedError
		if lease != nil || !plugin.IsDaemonRestartRequired(err) || !errors.As(err, &change) ||
			change.Surface != "refresh/daemon" || change.OldOwner != previous.Discovered.Manifest.Name ||
			change.NewOwner != replacement.Discovered.Manifest.Name {
			t.Fatalf("poll %d after owner change got lease=%v error=%v, want the refresh restart latch and no grant", polls, lease, err)
		}
		if polls == 2 {
			latched = err
		} else {
			if !errors.Is(err, latched) {
				t.Fatalf("retry lost the original restart latch: %v", err)
			}
			cancel()
		}
		return nil, err
	})
	loop := coreworker.NewWorkerLoop(poll, reporter, lifecycle, nil, nil, nil, identity, 1, time.Millisecond, time.Millisecond)
	if err := loop.Run(ctx); err != nil || polls != 3 {
		t.Fatalf("worker ran %d polls, want one initial poll and two refused retries: %v", polls, err)
	}
	if len(previousWire.captured) != 2 || previousWire.captured[0].method != daemonproto.MethodWorkerRegister ||
		previousWire.captured[1].method != public.MethodWorkerLease || len(replacementWire.captured) != 0 {
		t.Fatalf("latched worker contacted a provider: previous=%v replacement=%v", previousWire.captured, replacementWire.captured)
	}

	if err := pm.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := plugin.NewPluginManager()
	t.Cleanup(func() { _ = restarted.Close() })
	restartedProvider, restartedWire := newProvider(replacement.Discovered.Manifest.Name, plugin.SourceProject)
	restartedWire.responses[public.MethodWorkerLease] = grant
	restarted.InsertTestPlugin(restartedProvider.Discovered.Manifest.Name, restartedProvider)
	reconcile(restarted)
	newLeaser, _, newLifecycle := newPluginWorkerBackend(workerDaemonRouter(restarted))
	if registration, err := newLifecycle.Register(t.Context(), identity); err != nil || !registration.Accepted {
		t.Fatalf("restarted worker registration = %v, %v", registration, err)
	}
	lease, err := newLeaser.LeaseTask(t.Context())
	if err != nil || lease == nil || lease.TaskID != "pending-task" || lease.LeaseGeneration != run.Lease.Generation {
		t.Fatalf("restarted worker lease = %v, %v", lease, err)
	}
	t.Log("two polls returned the same restart latch without a provider request; fresh registration received the pending grant")
}

func TestWorkerOmega_RestartLatchDropsStaleMap(t *testing.T) {
	for name, failure := range map[string]error{
		"restart-required": fmt.Errorf("routed metrics: %w", &plugin.DaemonBindingsChangedError{
			Surface: "worker omega", OldOwner: "owner-before", NewOwner: "owner-after", Reason: "component owner changed",
		}),
		"transient": errors.New("temporary provider failure"),
	} {
		t.Run(name, func(t *testing.T) {
			pm := plugin.NewPluginManager()
			t.Cleanup(func() { _ = pm.Close() })
			transport := plugin.NewEmbeddedTransport()
			if err := transport.RegisterHandler("daemon", daemonproto.MethodMetrics, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"engine-before":{"omega":0.6,"stable":true}}`), nil
			}); err != nil {
				t.Fatal(err)
			}
			pm.LoadEmbeddedWithTransport(&plugin.Manifest{Name: "owner-before", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}})}, transport)
			var routedError error
			router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), pm.ComponentBindings("daemon"), func(string) error { return routedError })
			q := &pluginOmegaQuerier{router: router, ttl: time.Hour}
			before := q.omegaMap(context.Background())
			if entry, ok := before["engine-before"]; !ok || entry.Omega != 0.6 || !entry.Stable {
				t.Fatalf("initial metrics = %v, want engine-before", before)
			}
			routedError = failure
			if _, err := q.fetch(context.Background()); !errors.Is(err, failure) {
				t.Fatalf("fixture routed error = %v, want original failure", err)
			}
			q.fetched = time.Time{}
			for read := 0; read < 2; read++ {
				got := q.omegaMap(context.Background())
				if name == "restart-required" {
					if got != nil {
						t.Fatalf("read %d: restart latch must drop stale omega map; got %v", read, got)
					}
				} else if !reflect.DeepEqual(got, before) {
					t.Fatalf("transient read %d = %v, want last good map %v", read, got, before)
				}
			}
			if name == "restart-required" {
				if q.hasCache || q.cache != nil {
					t.Fatal("restart latch must erase cached omega metrics")
				}
				routedError = nil
				if got := q.omegaMap(context.Background()); got != nil {
					t.Fatalf("restart latch must persist even if provider recovers; got %v", got)
				}
				if omega, stable := q.GetEngineOmegaAtGate(context.Background(), "engine-before", "gate"); omega != 0 || stable {
					t.Fatalf("latched public omega lookup = (%v, %t), want no signal", omega, stable)
				}
			} else if !q.hasCache || !reflect.DeepEqual(q.cache, before) {
				t.Fatal("transient failure must retain the old cache")
			}
		})
	}
}

func TestWorkerLivenessCLI_RestartLatchIsReturned(t *testing.T) {
	failure := fmt.Errorf("pulse: %w", &plugin.DaemonBindingsChangedError{Surface: "worker liveness", Reason: "owner changed"})
	tool := withLivenessReader(t, &cliFakeLiveness{err: failure}, consumerliveness.Policy{})
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	err := runWorkerLiveness(context.Background(), cmd, tool)
	if !errors.Is(err, failure) || out.Len() != 0 {
		t.Fatalf("CLI restart latch must return original error without an unavailable document; stdout=%q error=%v", out.String(), err)
	}
}
