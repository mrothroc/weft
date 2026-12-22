//go:build darwin || linux

package workerhardening

import (
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestHardeningProviderSource(t *testing.T) {
	source := os.DirFS(e2eutil.FindRepoRoot())
	generated, err := hardeningProviderSource(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{
		"hardeningProviderRegister(b, pulses)",
		"b.hardeningHandleRenew(ctx, params)",
		"WH_RENEW_LEASE at=",
		"hardeningProviderComplete(b)",
		"b.hardeningHandleComplete(ctx, params)",
		"WH_COMPLETE at=",
		"b.hardeningRegistrationAdvisory(admitted, pulses, old)",
		"b.hardeningRegistrationAdvisory(admitted, pulses, candidate)",
		"b.hardeningHandleHeartbeat(ctx, params, pulses)",
		"pulses.record(ctx, projectRoot, workerID, b.recordPulse)",
		"b.heartbeatLosses(ctx)",
	} {
		if !strings.Contains(string(generated), call) {
			t.Errorf("generated provider is missing %s", call)
		}
	}
}

func TestHardeningProviderSourceDrift(t *testing.T) {
	const worker = hardeningProviderDir + "/bridge_daemon_worker.go"
	const binding = hardeningProviderDir + "/bridge_daemon_worker_binding.go"
	const liveness = hardeningProviderDir + "/bridge_daemon_liveness.go"
	const renewal = hardeningProviderDir + "/bridge_daemon_renewal.go"
	const terminal = hardeningProviderDir + "/bridge_daemon_worker_terminal.go"
	files := fstest.MapFS{}
	source := os.DirFS(e2eutil.FindRepoRoot())
	for _, path := range []string{worker, binding, liveness, renewal, terminal} {
		data, err := fs.ReadFile(source, path)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = &fstest.MapFile{Data: data}
	}
	for _, tc := range []struct {
		name, path, from, to, message string
	}{
		{"missing declaration", worker, "func RegisterDaemonWorkerHandlers(", "func movedWorkerRegistrar(", "expected one RegisterDaemonWorkerHandlers declaration, found 0"},
		{"receiver drift", liveness, "func (b *daemonWorkerBackend) pulseIfRegistered", "func (b *otherBackend) pulseIfRegistered", "(pulseIfRegistered): expected 1 occurrence(s) of \"func (b *daemonWorkerBackend) pulseIfRegistered"},
		{"missing renew selector", worker, "return b.handleRenew", "return b.otherRenew", "(RegisterDaemonWorkerHandlers): expected 1 occurrence(s) of \"return b.handleRenew"},
		{"moved renewal call", renewal, "ack, err := leaser.RenewLease(ctx, *p.Lease)", "ack, err := otherRenew(ctx, *p.Lease)", "(handleRenew): expected 1 occurrence(s) of \"ack, err := leaser.RenewLease(ctx, *p.Lease)\", found 0"},
		{"duplicate heartbeat selector", worker, "return b.handleHeartbeat\n", "if true {\nreturn b.handleHeartbeat\n}\nreturn b.handleHeartbeat\n", "return b.handleHeartbeat\\n\", found 2"},
		{"missing registration advisory", binding, "b.registrationAdvisory(admitted, old)", "b.otherAdvisory(admitted, old)", "(handleRegister): expected 2 occurrence(s) of \"b.registrationAdvisory(admitted, \", found 1"},
		{"moved pulse boundary", liveness, "err := b.recordPulse(ctx, projectRoot, workerID)", "err := b.otherPulse(ctx, projectRoot, workerID)", "(pulseIfRegistered): expected 1 occurrence(s) of \"b.recordPulse(ctx, projectRoot, workerID)\", found 0"},
		{"missing complete declaration", terminal, "func (b *daemonWorkerBackend) handleComplete(", "func movedComplete(", "expected one handleComplete declaration, found 0"},
		{"moved completion call", terminal, "return fixed.reporter.Complete(ctx, taskID, p.Result)", "return otherComplete(ctx, taskID, p.Result)", "(handleComplete): expected 1 occurrence(s) of \"return fixed.reporter.Complete(ctx, taskID, p.Result)\", found 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := files[tc.path]
			changed := strings.Replace(string(original.Data), tc.from, tc.to, 1)
			if changed == string(original.Data) {
				t.Fatalf("control did not change %q", tc.from)
			}
			files[tc.path] = &fstest.MapFile{Data: []byte(changed)}
			t.Cleanup(func() { files[tc.path] = original })
			if _, err := hardeningProviderSource(files); err == nil || !strings.Contains(err.Error(), tc.path) || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("provider source drift returned %v, want %q in %s", err, tc.message, tc.path)
			}
		})
	}
}
