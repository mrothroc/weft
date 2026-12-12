package cli

import (
	"context"
	"testing"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestContinuationWorkerNegotiation(t *testing.T) {
	for _, name := range []string{"legacy", "managed", "spoof", "refused"} {
		t.Run(name, func(t *testing.T) {
			router := processRecoveryFixtureRouter(t)
			binding := router.Binding("daemon")
			if name != "legacy" {
				binding.Capabilities = append(binding.Capabilities, plugin.CapabilityDecl{Name: public.CapabilityRunContinuation})
			}
			b := &pluginWorkerBackend{router: plugin.NewPinnedComponentRouter(router, []plugin.ComponentBinding{binding}, nil)}
			p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			kind := workspaceManaged
			if name == "spoof" {
				p = executor.NewTmpdirProvisioner()
				kind = workspaceTmpdir
			}
			id, err := declaredWorkerWorkspaceIdentity(worker.WorkerIdentity{WorkerID: "worker", Labels: map[string]string{public.RunContinuationLabel: "v1"}}, kind, p, executor.ProcessDrainPolicy{})
			if err != nil {
				t.Fatal(err)
			}
			if name == "spoof" {
				if _, ok := id.Labels[public.RunContinuationLabel]; ok {
					t.Fatal("workspace trusted user label")
				}
				// Even a stale candidate must be removed by registration.
				id.Labels[public.RunContinuationLabel] = "v1"
			}
			var marker *public.WorkerParkedStart
			b.routeFn = func(_ context.Context, method string, params, out any) error {
				switch method {
				case daemonproto.MethodWorkerRegister:
					selected := params.(daemonproto.WorkerRegisterParams).Identity.Labels[public.RunContinuationLabel]
					if (selected == "v1") != (name == "managed" || name == "refused") {
						t.Fatal("unexpected negotiation", selected)
					}
					out.(*worker.RegisterResponse).Accepted = name != "refused"
				case public.MethodWorkerLease:
					*out.(*public.WorkerLeaseResult) = public.WorkerLeaseResult{TaskID: "task", LeaseToken: "lease", Run: executor.RunBinding{Placement: "pool", PredecessorRunID: "before"}, ParkedStart: marker}
				default:
					t.Fatal(method)
				}
				return nil
			}
			if _, err := b.Register(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if b.continuation.Load() != (name == "managed") {
				t.Fatal("selection did not follow accepted registration")
			}
			lease, err := b.LeaseTask(t.Context())
			if name == "managed" && err == nil || name != "managed" && (err != nil || lease.CapturePark) {
				t.Fatal("missing marker selection", err)
			}
			marker = &public.WorkerParkedStart{Version: 1, Kind: "ordinary"}
			lease, err = b.LeaseTask(t.Context())
			if name == "managed" && (err != nil || !lease.CapturePark || lease.ParkedStart != nil) || name != "managed" && err == nil {
				t.Fatal("wrong negotiated lease", err)
			}
		})
	}
}
