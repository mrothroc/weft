package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
)

func TestAdhocReferenceLazyAttachmentConformance(t *testing.T) {
	t.Parallel()
	conformancetest.RunAdhocIssuerAttachments(t, "weft-local", func(t *testing.T, launch daemonproto.AdhocLaunchBootstrap, issuer *conformancetest.AdhocIssuer) conformancetest.AdhocFixture {
		f := newCoordFixture(t)
		issuer.Now = time.Now().UTC()
		if err := f.host.Close(); err != nil {
			t.Fatal(err)
		}
		hostPath := filepath.Join(f.root, ".weft", "daemon.db")
		if err := os.Rename(hostPath, filepath.Join(t.TempDir(), "retained-host.db")); err != nil {
			t.Fatal(err)
		}
		p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.runtimeInputs(t)))
		if err != nil {
			t.Fatal(err)
		}
		registry := NewRegistry()
		registerTaskAdhocLaunchHandlers(registry, p, launch, nil)
		invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			return registry.HandleRequest(ctx, "conformance", hostproto.ComponentDaemon, method, raw)
		}
		raw, err := invoke(t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
		if err != nil {
			t.Fatal(err)
		}
		c, err := daemonproto.DecodeAdhocContractResult(raw)
		if err != nil {
			t.Fatal(err)
		}
		var scope daemonproto.AdhocEffectScope
		if err = f.store.WithTx(t.Context(), func(tx storage.Store) error {
			var e error
			scope, e = sqlite.AdhocTaskScope(t.Context(), tx, c.AdhocAttachmentScope, f.task)
			return e
		}); err != nil {
			t.Fatal(err)
		}
		return conformancetest.AdhocFixture{Scope: scope, Invoke: invoke, Observe: func() conformancetest.AdhocObservation { return sqlitetest.ObserveAdhoc(t, f.store.DB(), f.task) }, Restart: func() { registry = NewRegistry(); registerTaskAdhocLaunchHandlers(registry, p, launch, nil) }, Relaunch: func(next daemonproto.AdhocLaunchBootstrap) {
			launch = next
			registry = NewRegistry()
			registerTaskAdhocLaunchHandlers(registry, p, launch, nil)
		}, HostResourcesAbsent: func() bool { _, err := os.Stat(hostPath); return os.IsNotExist(err) }}
	})
}
