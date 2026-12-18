package dispatch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/process"
)

func namedKeyFixture(t *testing.T, root string) (*Service, *namedPlacementRPC, DispatchInput) {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	service, rpc, _, input := namedPlacementFixture(t)
	service.deps.ProjectRoot = root
	service.deps.ProcessResolver, err = process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"fixture": []byte(resumedWorkflow)}))
	if err != nil {
		t.Fatal(err)
	}
	return service, rpc, input
}

func TestNamedPlacementAdmissionKeyIndependentOfRootLength(t *testing.T) {
	for name, key := range map[string]string{"ordinary": "named-key", "escaped": strings.Repeat("<", 256)} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for utf8.RuneCountInString(root) < 300 {
				root = filepath.Join(root, strings.Repeat("r", 48))
			}
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			service, rpc, input := namedKeyFixture(t, root)
			if utf8.RuneCountInString(service.deps.ProjectRoot) < 300 {
				t.Fatal("short physical root")
			}
			input.AdmissionKey = key
			rpc.terminalReply = namedTerminalReply(namedCompletePayload, "")
			out, record, err := submitNamedFixture(t, service, input)
			if err != nil {
				t.Fatal(err)
			}
			if rpc.request.Labels[daemonproto.PlacementLabelProjectRoot] != service.deps.ProjectRoot ||
				len(rpc.envelopes) != 1 || rpc.staged != 1 || out.WorkspaceState != admissionstore.WorkspaceStaged {
				t.Fatal("expected one enqueue and staging with the physical root")
			}
			if out.Terminal == nil || out.Terminal.Kind != executor.TerminalReportComplete ||
				out.Terminal.ProviderCompletion == nil || out.Terminal.ProviderCompletion.ProviderID != "fixture" {
				t.Fatal("missing attributed completion")
			}
			stored, found, err := service.journal().ReadPlacementTerminalObservation(t.Context(), record)
			if err != nil || !found || stored.Kind != out.Terminal.Kind || stored.RunID != out.RunID || stored.ProviderID != "fixture" {
				t.Fatalf("completion was not durable: found=%v err=%v", found, err)
			}
			if out.AdmissionKey != key || len(rpc.request.AdmissionKey) != 84 || rpc.request.AdmissionKey != record.ProviderAdmissionKey {
				t.Fatalf("wrong key projection: provider length=%d", len(rpc.request.AdmissionKey))
			}
		})
	}
}

// Seed both copies before the first envelope is built.
func seedNamedProviderKey(t *testing.T, service *Service, input DispatchInput, key string) admissionstore.Record {
	t.Helper()
	p, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	p.FinalizeSession(t.Context())
	r := p.admission
	if key == "" {
		raw, err := json.Marshal([]string{r.Scope, r.Kind, r.Key})
		if err != nil {
			t.Fatal(err)
		}
		key = "admission:v1:" + string(raw)
		if len(key) > 512 {
			t.Fatalf("legacy fixture needs a shorter root: key size %d", len(key))
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(service.deps.ProjectRoot, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		"UPDATE dispatch_admissions SET provider_admission_key=? WHERE run_id=?",
		"UPDATE dispatch_enqueue_submissions SET provider_admission_key=? WHERE run_id=? AND request IS NULL",
	} {
		result, err := tx.Exec(stmt, key, r.Run.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("seeded %d rows: %v", n, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	r.ProviderAdmissionKey = key
	return r
}

func TestNamedPlacementAdmissionKeyLimits(t *testing.T) {
	const marker = "private-marker"
	key := func(n int) string { return marker + "é" + strings.Repeat("k", n-len(marker+"é")) }
	t.Run("producer", func(t *testing.T) {
		s, rpc, h, input := namedPlacementFixture(t)
		input.AdmissionKey = key(257)
		_, err := s.Dispatch(t.Context(), input)
		if err == nil || !strings.Contains(err.Error(), "admission_key") || !strings.Contains(err.Error(), "256 bytes") || strings.Contains(err.Error(), marker) {
			t.Fatalf("expected redacted 256-byte refusal, got %v", err)
		}
		if len(rpc.calls) != 0 || h.calls != 0 {
			t.Fatal("invalid producer reached provider or hydration")
		}
		input.AdmissionKey = key(256)
		out, err := s.Dispatch(t.Context(), input)
		if err != nil || out.AdmissionKey != input.AdmissionKey {
			t.Fatalf("valid producer key refused: %v", err)
		}
	})
	for _, n := range []int{512, 513} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, rpc, _, input := namedPlacementFixture(t)
			r := seedNamedProviderKey(t, s, input, key(n))
			snap, err := decodeNamedSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			req := snap.Request
			req.Run, req.AdmissionKey = r.Run, key(n)
			req.Run.DispatchedAt = time.Now().UTC()
			wire, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			_, err = daemonproto.DecodePlacementEnqueueRequest(wire, snap.Contract)
			if (err == nil) != (n == 512) || daemonproto.ValidLifecycleID(key(n)) != (n == 512) {
				t.Fatalf("unexpected wire boundary at %d: %v", n, err)
			}
			rpc.calls = nil
			out, err := NewService(s.deps).Dispatch(t.Context(), input)
			if n == 512 {
				if err != nil || out.WorkspaceState != admissionstore.WorkspaceStaged || rpc.request.AdmissionKey != key(n) {
					t.Fatalf("valid provider key refused: %v", err)
				}
				return
			}
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams ||
				!strings.Contains(pe.Message, "admission_key") || !strings.Contains(pe.Message, "512 bytes") {
				t.Fatalf("expected field and 512-byte limit, got %v", err)
			}
			raw, err := json.Marshal(pe)
			if err != nil || strings.Contains(string(raw), marker) || len(rpc.calls) != 0 {
				t.Fatal("unsafe key refusal or provider call")
			}
		})
	}
}

func TestNamedPlacementLegacyAdmissionKeyReplay(t *testing.T) {
	// Keep the original embedded path short enough for the old wire format.
	root, err := os.MkdirTemp("", "ak")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	s, rpc, input := namedKeyFixture(t, root)
	r := seedNamedProviderKey(t, s, input, "")
	s.deps.MintRunID = func() string { t.Fatal("replay minted a new run"); return "" }
	rpc.terminalReply = namedTerminalReply(namedCompletePayload, "")
	providers := s.deps.Placements.(*fakeNamedPlacements).providers
	provider := providers[input.Placement]
	ledger := map[string]daemonproto.EnqueueResult{}
	var first []byte
	sends := 0
	provider.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodEnqueue {
			return rpc.call(ctx, method, raw)
		}
		sends++
		params, req, err := daemonproto.DecodePlacementEnqueueParams(raw, rpc.contract)
		if err != nil {
			t.Fatal(err)
		}
		if req.AdmissionKey != r.ProviderAdmissionKey || req.Run.RunID != r.Run.RunID || params.ExpectedDedupNamespaceID != rpc.contract.DedupNamespaceID {
			t.Fatal("legacy provider identity changed")
		}
		if accepted, ok := ledger[req.AdmissionKey]; ok {
			if params.RequestDigest != rpc.digest || !bytes.Equal(first, raw) {
				t.Fatal("resend changed frozen request")
			}
			return json.Marshal(accepted)
		}
		first = bytes.Clone(raw)
		_, err = rpc.call(ctx, method, raw)
		if err != nil {
			return nil, err
		}
		ledger[req.AdmissionKey] = rpc.accepted
		return nil, errNamedFixtureLostEnqueue
	}
	providers[input.Placement] = provider
	lost, _, err := submitNamedFixture(t, NewService(s.deps), input)
	if !errors.Is(err, errNamedFixtureLostEnqueue) || lost.DispatchedAt.IsZero() {
		t.Fatalf("expected uncertain enqueue: %v", err)
	}
	out, _, err := submitNamedFixture(t, NewService(s.deps), input)
	if err != nil || sends != 2 || len(ledger) != 1 || rpc.staged != 1 ||
		out.Terminal == nil || out.Terminal.Kind != executor.TerminalReportComplete || out.RunID != lost.RunID || !out.DispatchedAt.Equal(lost.DispatchedAt) {
		t.Fatalf("legacy replay failed: sends=%d admissions=%d err=%v", sends, len(ledger), err)
	}
	rpc.calls = nil
	replay, _, err := submitNamedFixture(t, NewService(s.deps), input)
	if err != nil || replay.RunID != out.RunID || replay.Terminal == nil || replay.Terminal.Kind != out.Terminal.Kind ||
		sends != 2 || len(rpc.calls) != 0 {
		t.Fatalf("accepted replay did not reuse observation: %v", err)
	}
}
