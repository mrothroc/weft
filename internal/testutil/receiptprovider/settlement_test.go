package receiptprovider

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestSettlementNativeSnapshotRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider.json")
	p, err := OpenSettlement(path, daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "task", Revision: "r1", Question: "question", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	contract, err := p.SettlementBackend().Contract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if contract.Contract != daemonproto.DispatchSettlementContract {
		t.Fatal("wrong extension")
	}
	reopened, err := OpenSettlement(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.SettlementBackend().ListPending(t.Context(), daemonproto.DispatchSettlementPendingParams{Version: 1, ExpectedProviderNamespace: p.Namespace, RepoRoot: "/project", TaskID: "task"})
	if err != nil || len(rows.Escalations) != 1 || reopened.Namespace != p.Namespace {
		t.Fatal("snapshot was not durable", err)
	}
}

// A failed snapshot commit may have reached rename. Fail closed until a fresh
// process reads durable truth, rather than serving the reverted memory copy.
func TestSettlementStorageFailureRequiresRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p, err := OpenSettlement(filepath.Join(dir, "provider.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err = p.RotateSnapshot(); err == nil {
		t.Fatal("missing storage accepted snapshot")
	}
	_, err = p.SettlementBackend().ListPending(t.Context(), daemonproto.DispatchSettlementPendingParams{Version: 1, ExpectedProviderNamespace: p.Namespace, RepoRoot: "/project", TaskID: "task"})
	if err == nil {
		t.Fatal("uncertain native storage remained available")
	}
}
