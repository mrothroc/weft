package pluginserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestAdhocReferenceBridgeWithoutHostStorage(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	keys, err := f.host.ReferenceKeys(t.Context(), "weft-local")
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.runtimeInputs(t)))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry()
	registerTaskAdhocHandlers(t, r, p, daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: "weft-local", Keys: keys}, nil)
	raw, err := r.HandleRequest(t.Context(), "contract", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		t.Fatal(err)
	}
	contract, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	var scope daemonproto.AdhocEffectScope
	if err = f.store.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		scope, e = sqlite.AdhocTaskScope(t.Context(), tx, contract.AdhocAttachmentScope, f.task)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	request, err := f.host.IssueTaskEffect(t.Context(), f.adapter.Grant, f.adapter.Binding, adhoclease.TaskEffectRequest{VerificationKeys: keys, Scope: scope, Kind: "reserve", OperationID: "reserve-v2", Command: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.root, ".weft", "daemon.db")
	moved := filepath.Join(t.TempDir(), "host-only.db")
	if err = os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Rename(moved, path); err != nil {
			t.Error(err)
		}
	}()
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("host DB absence control failed")
	}
	raw, err = json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	response, err := r.HandleRequest(t.Context(), "reserve", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocReserve, raw)
	if err != nil {
		t.Fatal(err)
	}
	result, err := daemonproto.DecodeAdhocEffectResult(response, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Receipt.Phase != "reserved" {
		t.Fatalf("policy effect refused: %+v", result)
	}
	if f.count(t, "adhoc_effect_consumptions") != 1 || f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("missing atomic guard/receipt")
	}
}

func TestAdhocReferenceErrorsAreRedacted(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	before, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "private-provider-diagnostic"
	if _, err := f.store.DB().Exec(`CREATE TRIGGER reject_receipt BEFORE INSERT ON adhoc_effect_consumptions BEGIN SELECT RAISE(ABORT,'private-provider-diagnostic'); END;`); err != nil {
		t.Fatal(err)
	}
	request, err := f.host.IssueTaskEffect(t.Context(), f.adapter.Grant, f.adapter.Binding, adhoclease.TaskEffectRequest{Scope: f.adapter.Scope, VerificationKeys: f.adapter.Bootstrap.Keys, Kind: "reserve", OperationID: "redaction-operation", Command: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.adapter.Call(t.Context(), daemonproto.MethodTaskAdhocReserve, raw)
	if err == nil {
		t.Fatal("injected provider transaction failure was not reached")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("provider cause leaked before transport persistence:", err)
	}
	after, e := f.store.GetTask(t.Context(), f.task)
	if e != nil {
		t.Fatal(e)
	}
	if before.ClaimedBy != after.ClaimedBy || before.LockedBy != after.LockedBy || before.Status != after.Status || f.count(t, "work_sessions") != 0 {
		t.Fatal("failed receipt transaction leaked task/lock/session effects")
	}
	if f.count(t, "adhoc_task_guards") != 0 || f.count(t, "adhoc_effect_consumptions") != 0 {
		t.Fatal("policy committed separately from its consumption receipt")
	}
}
