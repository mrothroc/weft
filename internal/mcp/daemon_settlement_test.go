package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

func TestProtocolSettlementPendingFetchesContractOnce(t *testing.T) {
	p, err := receiptprovider.OpenSettlement(filepath.Join(t.TempDir(), "documents.json"), daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "task", Revision: "r1", Question: "question", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	requests := make(map[string]int)
	invoke := DaemonInvoke(func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		requests[method]++
		return p.Invoke(ctx, method, params)
	})
	client := NewProtocolEscalationProvider(invoke, "/project")
	if _, err := client.PendingForTask(t.Context(), "task"); err != nil {
		t.Fatal(err)
	}
	if got := requests[daemonproto.MethodDispatchSettlementContract]; got != 1 {
		t.Fatalf("settlement_contract requests = %d, want 1", got)
	}
}

func TestProtocolSettlementPendingAndNoLegacyResolution(t *testing.T) {
	p, err := receiptprovider.OpenSettlement(filepath.Join(t.TempDir(), "documents.json"), daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "task", Revision: "r1", Question: "question", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	client := NewProtocolEscalationProvider(p.Invoke, "/project")
	rows, err := client.PendingForTask(t.Context(), "task")
	if err != nil || len(rows) != 1 || rows[0].Revision != "r1" {
		t.Fatal("remote context missing", err)
	}
	if _, err = client.ResolveEscalation(t.Context(), "decision", "answer", "actor"); !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) {
		t.Fatal("ordinary resolution fallback allowed", err)
	}
}

func TestProtocolSettlementNamespaceMismatchPreservesRefusals(t *testing.T) {
	p, err := receiptprovider.OpenSettlement(filepath.Join(t.TempDir(), "documents.json"), daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "task", Revision: "r1", Question: "question", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	requests := make(map[string]int)
	invoke := DaemonInvoke(func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		requests[method]++
		raw, err := p.Invoke(ctx, method, params)
		if err != nil || method != daemonproto.MethodDispatchLifecycleContract {
			return raw, err
		}
		contract, err := daemonproto.DecodeDispatchLifecycleContractResult(raw)
		if err != nil {
			return nil, err
		}
		contract.ProviderNamespace = "other-namespace"
		return json.Marshal(contract)
	})
	client := NewProtocolEscalationProvider(invoke, "/project")
	rows, err := client.PendingForTask(t.Context(), "task")
	if !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) || !errors.Is(err, dispatcherrors.ErrNamespace) || len(rows) != 0 {
		t.Fatalf("namespace mismatch lost typed refusals: rows=%+v err=%v", rows, err)
	}
	if got := requests[daemonproto.MethodEscalationListPending]; got != 0 {
		t.Fatalf("pending requests = %d, want 0", got)
	}
}
