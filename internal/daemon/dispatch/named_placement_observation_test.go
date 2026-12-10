package dispatch

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

const namedCompletePayload = `{"Kind":"complete","Result":{"success":true},"result_reference":null,"result_absence_reason":"provider_reported"}`

func namedTerminalReply(payload string, classification executor.ProviderResultClassification) func(daemonproto.PlacementTerminalReceiptParams) (json.RawMessage, error) {
	return func(params daemonproto.PlacementTerminalReceiptParams) (json.RawMessage, error) {
		event := &executor.RunEvent{
			SchemaVersion: 1, RunID: params.RunAdmission.RunID, Attempt: 2, EventID: "event-9",
			Producer: "untrusted-producer", Sequence: 9, LeaseGeneration: "generation", Kind: "terminal_outcome",
			Timestamp: params.RunAdmission.DispatchedAt, EvidenceLevel: "observed", Durability: "required", Payload: json.RawMessage(payload),
		}
		return json.Marshal(daemonproto.PlacementTerminalReceiptResult{
			PlacementTerminalReceiptParams: params, ReportedResult: classification,
			Receipt: &executor.EventReceipt{EventID: event.EventID, Sequence: event.Sequence, Accepted: true, Guarantee: "journaled", Event: event},
		})
	}
}

func TestNamedPlacementTerminalObservation(t *testing.T) {
	for _, tc := range []struct {
		name, payload, terminal string
		classification          executor.ProviderResultClassification
		transportError          bool
	}{
		{name: "complete", payload: namedCompletePayload, terminal: `"terminal":{"kind":"complete","provider_completion":{"provider_id":"fixture","source":"provider_reported","delivery_evidence":"none"}}`},
		{name: "over_size", payload: namedCompletePayload, classification: executor.ProviderResultOverSize, terminal: `"reported_result":"over_size"`},
		{name: "fail", payload: `{"Kind":"fail","Reason":"private reason marker"}`, terminal: `"terminal":{"kind":"fail"}`},
		{name: "null"},
		{name: "transport_error", transportError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, rpc, _, input := namedPlacementFixture(t)
			if tc.payload != "" {
				rpc.terminalReply = namedTerminalReply(tc.payload, tc.classification)
			}
			if tc.transportError {
				rpc.terminalReply = func(daemonproto.PlacementTerminalReceiptParams) (json.RawMessage, error) {
					return nil, errors.New("private transport marker")
				}
			}
			out, record, err := submitNamedFixture(t, service, input)
			if err != nil || out.RunID != "named-run" || out.AdmissionKey != input.AdmissionKey || out.WorkspaceState != admissionstore.WorkspaceStaged {
				t.Fatalf("expected staged acceptance, got %+v, %v", out, err)
			}
			body, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			if tc.terminal != "" && !strings.Contains(string(body), tc.terminal) {
				t.Errorf("outcome %s is missing %s", body, tc.terminal)
			}
			if tc.terminal == "" && strings.Contains(string(body), `"terminal"`) || strings.Contains(string(body), "marker") {
				t.Errorf("unexpected terminal details in %s", body)
			}
			if len(rpc.calls) != 4 || rpc.calls[3] != daemonproto.MethodPlacementTerminalReceipt {
				t.Errorf("want one terminal receipt read after staging, calls = %v", rpc.calls)
			}
			stored, found, err := service.journal().ReadPlacementTerminalObservation(t.Context(), record)
			if tc.terminal == "" {
				if err != nil || found {
					t.Errorf("unexpected committed observation: found=%t err=%v", found, err)
				}
				return
			}
			if err != nil || !found || stored.EventID != "event-9" {
				t.Fatalf("observation was not committed: event=%q found=%t err=%v", stored.EventID, found, err)
			}
			params := daemonproto.PlacementTerminalReceiptParams{
				RunAdmission: rpc.accepted.RunAdmission, AdmissionKey: rpc.accepted.AdmissionKey, DedupNamespaceID: rpc.accepted.DedupNamespaceID,
			}
			raw, err := namedTerminalReply(tc.payload, tc.classification)(params)
			if err != nil {
				t.Fatal(err)
			}
			var receipt map[string]json.RawMessage
			if err := json.Unmarshal(raw, &receipt); err != nil {
				t.Fatal(err)
			}
			delete(receipt, "run_admission")
			delete(receipt, "admission_key")
			delete(receipt, "dedup_namespace_id")
			raw, err = json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			wantDigest, err := daemonproto.DispatchRequestDigest(raw)
			if err != nil || stored.ReceiptDigest != wantDigest {
				t.Fatalf("observation digest did not cover the receipt and classification: got=%q want=%q err=%v", stored.ReceiptDigest, wantDigest, err)
			}
		})
	}
}

func TestNamedPlacementTerminalReplayUsesDurableObservation(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.terminalReply = namedTerminalReply(namedCompletePayload, executor.ProviderResultExplicitEmpty)
	first, _, err := submitNamedFixture(t, service, input)
	if err != nil {
		t.Fatal(err)
	}
	rpc.calls = nil
	replayed, _, err := submitNamedFixture(t, NewService(service.deps), input)
	body, _ := json.Marshal(replayed)
	firstBody, _ := json.Marshal(first)
	if err != nil || string(body) != string(firstBody) || !strings.Contains(string(body), `"reported_result":"explicit_empty"`) || len(rpc.calls) != 0 {
		t.Fatalf("restart did not return the committed observation: %s err=%v calls=%v", body, err, rpc.calls)
	}
}

func TestNamedPlacementTerminalReplayRefusesChangedProvider(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	_, record, err := submitNamedFixture(t, service, input)
	if err != nil {
		t.Fatal(err)
	}
	// Run identity is scoped to the provider, so only a frozen snapshot that
	// disagrees with its own scope reaches this guard. It must refuse first.
	db, err := sql.Open("sqlite", filepath.Join(service.deps.ProjectRoot, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `UPDATE dispatch_admissions SET frozen_request=json_set(frozen_request,'$.ProviderID','other') WHERE run_id=?`, record.Run.RunID); err != nil {
		t.Fatal(err)
	}
	rpc.calls = nil
	prepared, err := NewService(service.deps).PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if prepared != nil {
		defer prepared.FinalizeSession(t.Context())
	}
	if !errors.Is(err, admissionstore.ErrConflict) || !strings.Contains(err.Error(), "provider changed") || len(rpc.calls) != 0 {
		t.Fatalf("changed provider did not refuse before RPC: err=%v calls=%v", err, rpc.calls)
	}
}

func TestNamedPlacementTerminalObservationStaysWithItsProvider(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	mints := 0
	service.deps.MintRunID = func() string { mints++; return fmt.Sprintf("named-run-%d", mints) }
	rpc.terminalReply = namedTerminalReply(namedCompletePayload, "")
	first, record, err := submitNamedFixture(t, service, input)
	if err != nil || first.Terminal == nil {
		t.Fatalf("first dispatch did not observe completion: %+v err=%v", first, err)
	}
	providers := service.deps.Placements.(*fakeNamedPlacements).providers
	provider := providers[input.Placement]
	provider.Owner, provider.TaskOwner = "replacement", "replacement"
	providers[input.Placement] = provider
	// The fake provider stages only its first run, so the replacement's
	// upload may stay pending. Only run identity and attribution matter here.
	second, _, err := submitNamedFixture(t, NewService(service.deps), input)
	if second.RunID == "" || second.RunID == first.RunID {
		t.Fatalf("replacement provider replayed another provider's run: first=%q second=%q err=%v", first.RunID, second.RunID, err)
	}
	if second.Terminal != nil && second.Terminal.ProviderCompletion.ProviderID != "replacement" {
		t.Fatalf("replacement run attributed to %q", second.Terminal.ProviderCompletion.ProviderID)
	}
	stored, found, err := service.journal().ReadPlacementTerminalObservation(t.Context(), record)
	if err != nil || !found || stored.ProviderID != "fixture" {
		t.Fatalf("original observation changed: %+v found=%v err=%v", stored, found, err)
	}
}

func TestNamedPlacementTerminalDecodeRefusal(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.terminalReply = func(daemonproto.PlacementTerminalReceiptParams) (json.RawMessage, error) {
		return json.RawMessage(`{"private provider marker":true}`), nil
	}
	out, _, err := submitNamedFixture(t, service, input)
	body, _ := json.Marshal(out)
	if err == nil || !strings.Contains(err.Error(), out.RunID) || strings.Contains(err.Error(), "marker") ||
		out.WorkspaceState != admissionstore.WorkspaceStaged || strings.Contains(string(body), `"terminal"`) {
		t.Fatalf("expected sanitized decode refusal with staged acceptance: %s err=%v", body, err)
	}
}

func TestNamedPlacementTerminalLegacySnapshot(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	prepared, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	db, err := sql.Open("sqlite", filepath.Join(service.deps.ProjectRoot, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var providerID sql.NullString
	if err := db.QueryRow("SELECT json_extract(frozen_request,'$.ProviderID') FROM dispatch_admissions WHERE run_id=?", prepared.admission.Run.RunID).Scan(&providerID); err != nil || providerID.String != "fixture" {
		t.Fatalf("fresh admission did not freeze provider ID: %q, %v", providerID.String, err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE dispatch_admissions SET frozen_request=json_remove(frozen_request,'$.ProviderID') WHERE run_id=?`,
		prepared.admission.Run.RunID); err != nil {
		t.Fatal(err)
	}
	rpc.terminalReply = namedTerminalReply(namedCompletePayload, "")
	out, _, err := submitNamedFixture(t, NewService(service.deps), input)
	body, _ := json.Marshal(out)
	if err != nil || out.WorkspaceState != admissionstore.WorkspaceStaged || strings.Contains(string(body), `"terminal"`) {
		t.Fatalf("legacy replay did not preserve acceptance only: %s err=%v", body, err)
	}
	for _, method := range rpc.calls {
		if method == daemonproto.MethodPlacementTerminalReceipt {
			t.Fatal("legacy replay called terminal provider")
		}
	}
}
