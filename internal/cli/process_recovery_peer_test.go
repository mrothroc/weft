package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

type recoveryBoundaryLeaser struct {
	backend *pluginWorkerBackend
	cancel  context.CancelFunc
	result  chan error
}

func (l recoveryBoundaryLeaser) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	lease, err := l.backend.LeaseTask(ctx)
	select {
	case l.result <- err:
	default:
	}
	if err != nil {
		l.cancel()
	}
	return lease, err
}
func TestProcessRecoveryCapabilityAbsentHasZeroEngineEffects(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	pm.InsertTestPlugin("old-provider", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "old-provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}})}, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: &releaseCLITransport{}})
	var sends, engines atomic.Int32
	backend := &pluginWorkerBackend{router: plugin.NewComponentRouter(pm), routeFn: func(_ context.Context, method string, _ any, out any) error {
		sends.Add(1)
		if method == daemonproto.MethodWorkerLease {
			ref := executor.LeaseRef{Token: "grant", Generation: "1"}
			*out.(*daemonproto.WorkerLeaseResult) = daemonproto.WorkerLeaseResult{RunContractVersion: 1, TaskID: "task", ExecutionID: "execution", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RequiredEngine: "fixture", TaskSpec: json.RawMessage(`{}`), Run: executor.RunBinding{RunID: "run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: ref}}
		}
		return nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	leaser := recoveryBoundaryLeaser{backend, cancel, result}
	loop := worker.NewWorkerLoop(leaser, backend, nil, func(string) (executor.RuntimeEngine, error) {
		engines.Add(1)
		cancel()
		return nil, errors.New("unexpected engine admission")
	}, inventoryLeaseProvisioner{root: t.TempDir()}, nil, worker.WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	if err := loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	var refusal error
	select {
	case refusal = <-result:
	default:
		t.Fatal("worker never checked lease admission")
	}
	var kind interface{ ErrorKind() string }
	if !errors.As(refusal, &kind) || kind.ErrorKind() != daemonproto.ErrorKindProcessDrainRequired {
		t.Fatal("capability-absent worker lacked typed admission refusal", refusal)
	}
	if sends.Load() != 0 || engines.Load() != 0 {
		t.Fatal("capability-absent provider produced engine or wire effects", sends.Load(), engines.Load())
	}
	_, err := backend.ResolveRunBinding(t.Context(), executor.LeaseBinding{})
	if !errors.As(err, &kind) || kind.ErrorKind() != daemonproto.ErrorKindProcessDrainRequired || sends.Load() != 0 {
		t.Fatal("saved binding bypassed absent capability", err)
	}
}
func TestProcessRecoveryHostGrantEntryPointsUseStrictGate(t *testing.T) {
	raw, err := os.ReadFile("daemon_worker_plugin_backend.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(raw)
	for _, name := range []string{"LeaseTask", "ResolveRunBinding"} {
		start := strings.Index(source, "func (b *pluginWorkerBackend) "+name+"(")
		if start < 0 {
			t.Fatal("missing grant entry", name)
		}
		body := source[start:]
		if end := strings.Index(body[1:], "\nfunc "); end >= 0 {
			body = body[:end+1]
		}
		gate, send := strings.Index(body, "b.requiredProcessHost(ctx)"), strings.Index(body, "b.route(ctx,")
		if gate < 0 || send < gate {
			t.Fatal("host grant entry bypassed capability gate", name)
		}
	}
	if strings.Contains(source, "DecodeWorkerLease(rawResult)") || strings.Contains(source, "DecodeWorkerResolveRunBindingResult(rawResult") {
		t.Fatal("host grant response retained staging decoder")
	}
}
