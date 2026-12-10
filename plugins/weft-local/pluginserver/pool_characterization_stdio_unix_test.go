//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/pooltest"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

const poolFixtureTTL = 30 * time.Second

func (h *poolCharacterization) NewWorker(id string) pooltest.Worker {
	h.t.Helper()
	registry := NewRegistry()
	var registration DaemonWorkerRegistration
	RegisterDaemonWorkerHandlers(registry, h.provider, func(r DaemonWorkerRegistration) { registration = r })
	backend, err := registration.backend.resolve()
	poolFixtureOK(h.t, "resolve registered worker backend", err)
	poolFixtureOK(h.t, "configure initial lease clock", backend.ownerLeaser().ConfigureLeaseClock(poolFixtureTTL, h.clock.read))

	router := h.framedRouter(registry)
	leaser, source, lifecycle := cli.NewPluginWorkerBackend(router)
	return pooltest.Worker{
		Identity: worker.WorkerIdentity{WorkerID: id, Engines: []string{poolFixtureEngine}, MaxParallel: 2,
			Labels: map[string]string{
				worker.ProjectRootLabel: h.root,
				// The shared pool contract re-grants an expired non-managed
				// grant; an expired tmpdir grant is held for its allocation.
				public.ExternalEffectWorkspaceKindLabel: public.ExternalEffectWorkspaceProject,
				public.WorkerAdmissionContractLabel:     public.WorkerAdmissionBoundLockAck,
			}},
		TaskLeaser: leaser, TaskSource: source, LeaseRenewer: leaser.(worker.LeaseRenewer), LeaseDecliner: leaser.(worker.LeaseDecliner),
		TaskLocker: poolFramedLocker{router},
		WorkerLifecycle: poolClockLifecycle{lifecycle, func() error {
			return backend.ownerLeaser().ConfigureLeaseClock(poolFixtureTTL, h.clock.read)
		}},
	}
}

func (h *poolCharacterization) framedRouter(registry *Registry) *plugin.ComponentRouter {
	h.t.Helper()
	link := &poolFramedTransport{session: startFramedTestSession(h.t, registry, nil)}
	manifest, err := plugin.ParseManifest(weftlocal.ManifestYAML)
	poolFixtureOK(h.t, "load provider capabilities", err)
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin(manifest.Name, &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: manifest}, State: plugin.StateActive,
		ActiveComps: map[string]bool{host.ComponentDaemon: true}, Transport: link,
	})
	h.t.Cleanup(func() { poolFixtureOK(h.t, "close worker router", manager.Close()) })
	return plugin.NewComponentRouter(manager)
}

type poolClockLifecycle struct {
	worker.WorkerLifecycle
	configure func() error
}

func (w poolClockLifecycle) Register(ctx context.Context, id worker.WorkerIdentity) (worker.RegisterResponse, error) {
	result, err := w.WorkerLifecycle.Register(ctx, id)
	if err == nil && result.Accepted {
		err = w.configure()
	}
	return result, err
}

type poolFramedLocker struct{ router *plugin.ComponentRouter }

func (l poolFramedLocker) LockTask(ctx context.Context, task, locker string) error {
	return l.call(ctx, host.MethodDaemonLock, task, locker)
}

func (l poolFramedLocker) UnlockTask(ctx context.Context, task, locker string) error {
	return l.call(ctx, host.MethodDaemonUnlock, task, locker)
}

func (l poolFramedLocker) call(ctx context.Context, method, task, locker string) error {
	raw, err := json.Marshal(host.LockParams{WorkerExecutionBinding: public.BindingFromContext(ctx), TaskID: task, LockerID: locker})
	if err != nil {
		return err
	}
	response, err := l.router.RouteDaemon(ctx, &plugin.Request{Type: plugin.TypeRequest, RequestID: uuid.NewString(), Method: method, Params: raw})
	if err == nil {
		_, err = host.DecodeDaemonResponse(method, response)
	}
	return cli.MapPluginWorkerError(ctx, err)
}

type poolFramedTransport struct {
	session *framedTestSession
	mu      sync.Mutex
}

// Each worker session exchanges one request at a time in this suite. Preserve
// protocol errors and verify the response belongs to the exact request.
func (l *poolFramedTransport) Send(ctx context.Context, request *plugin.Request) (*plugin.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, framedTestLimit)
	defer cancel()
	frame := *request
	deadline, _ := ctx.Deadline()
	frame.Deadline = timefmt.Format(deadline)
	select {
	case err := <-l.session.write(frame):
		if err != nil {
			return nil, err
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case line, ok := <-l.session.lines:
		if !ok {
			return nil, fmt.Errorf("stdio closed during %s", frame.Method)
		}
		var response transport.Response
		if err := json.Unmarshal(line, &response); err != nil {
			return nil, err
		}
		if response.Type != transport.TypeResponse || response.RequestID != frame.RequestID {
			return nil, fmt.Errorf("unexpected response to %s: type=%q request_id=%q", frame.Method, response.Type, response.RequestID)
		}
		return &response, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (*poolFramedTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (*poolFramedTransport) Close() error { return nil }
