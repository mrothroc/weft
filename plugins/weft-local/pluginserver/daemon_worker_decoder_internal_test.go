package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDaemonWorkerBackend_InvalidRegisterPreservesState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	b, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, registered := range []bool{false, true} {
		if registered {
			if _, err := b.handleRegister(context.Background(), json.RawMessage(`{"identity":{"worker_id":"worker"}}`)); err != nil {
				t.Fatal(err)
			}
		}
		owner, svc, leaser, reporter, bootRoot := b.ownerID(), b.ownerTaskSvc(), b.ownerLeaser(), b.ownerReporter(), b.snapshotBinding().root
		for _, raw := range []string{"", "null", "{}", `{"identity":{"worker_id":""}}`, `{"identity":{"worker_id":" \t"}}`} {
			_, err := b.handleRegister(context.Background(), json.RawMessage(raw))
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams {
				t.Fatalf("register %s error=%v", raw, err)
			}
			if b.isRegistered() != registered || b.ownerID() != owner || b.ownerTaskSvc() != svc || b.ownerLeaser() != leaser || b.ownerReporter() != reporter || b.snapshotBinding().root != bootRoot || b.snapshotBinding().acquisitionRoot != "" {
				t.Fatal("invalid registration changed backend state")
			}
		}
	}
}

func TestDaemonWorkerBackend_OutputRequiresToken(t *testing.T) {
	t.Parallel()
	// A missing backend cannot be reached before the operation's token refusal.
	b := &daemonWorkerBackend{}
	for _, raw := range []string{"", "null", "{}", `{"lease_token":""}`} {
		_, err := b.handleOutput(context.Background(), json.RawMessage(raw))
		var pe *transport.ProtocolError
		if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams {
			t.Fatalf("output %s error=%v", raw, err)
		}
	}
}
