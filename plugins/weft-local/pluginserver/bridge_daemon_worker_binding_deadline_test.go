package pluginserver

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// cancelOnlyAdmissionDeadline never expires on its own: it ends only when the
// request context is cancelled or the returned cancel func runs. Test fixtures
// that are not exercising the production registration budget install it so a
// loaded machine cannot turn a scheduled preparation pause into a refusal.
func cancelOnlyAdmissionDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(ctx)
}

// newTestDaemonWorkerBackend builds the production backend and replaces the
// production 250 ms admission budget with the cancel-only source. Every
// pluginserver test fixture constructs its backend through here; only
// TestWorkerBinding_ProductionAdmissionDeadline calls newDaemonWorkerBackend
// directly, to pin the production default.
func newTestDaemonWorkerBackend(p *weftlocal.Plugin, initialize ...func() error) (*daemonWorkerBackend, error) {
	b, err := newDaemonWorkerBackend(p, initialize...)
	if err != nil {
		return nil, err
	}
	b.admissionDeadline = cancelOnlyAdmissionDeadline
	return b, nil
}

func TestWorkerBinding_ExpiredPreparationRefusal(t *testing.T) {
	f := newWorkerBindingFixture(t)
	f.b.admissionDeadline = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithDeadline(ctx, time.Now().Add(-time.Millisecond))
	}
	_, err := f.call(t, hostproto.MethodWorkerRegister, bindingRegisterParams("worker-a", f.rootA))
	assertWorkerBindingError(t, err, "CONFLICT", workerBindingBusyErrorKind)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) {
		t.Fatalf("refusal=%v", err)
	}
	if refusal.Message != "registration preparation expired; retry" {
		t.Fatalf("refusal message=%q, want %q", refusal.Message, "registration preparation expired; retry")
	}
}

func TestWorkerBinding_ProductionAdmissionDeadline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	root, storeDir := t.TempDir(), t.TempDir()
	store, err := sqlite.New(filepath.Join(storeDir, "binding.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	b, err := newDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	preparation, cancel := b.admissionDeadline(context.Background())
	defer cancel()
	deadline, ok := preparation.Deadline()
	if !ok {
		t.Fatal("production preparation context has no deadline")
	}
	after := time.Now()
	if deadline.Before(before.Add(workerBindingAdmissionBudget)) || deadline.After(after.Add(workerBindingAdmissionBudget)) {
		t.Fatalf("preparation deadline=%s, want %s after derivation", deadline, workerBindingAdmissionBudget)
	}
}
