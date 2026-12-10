package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func decisionClientCanonical(t *testing.T, name string) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "core", "plugin", "daemonproto", "conformancetest", "testdata", "outside_decision", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func TestNativeDecisionClientStrictBothDirections(t *testing.T) {
	for _, badResponse := range []bool{false, true} {
		calls := 0
		invoke := func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			calls++
			request, err := public.DecodeOutsideDecisionRequest(method, raw)
			if err != nil {
				return nil, err
			}
			_ = request
			names := map[string]string{
				public.MethodOutsideDecisionContract:           "contract",
				public.MethodOutsideDecisionContext:            "context",
				public.MethodOutsideDecisionInventory:          "inventory",
				public.MethodOutsideDecisionPublish:            "publish",
				public.MethodOutsideDecisionPublicationRead:    "publication_read",
				public.MethodOutsideDecisionSelectionAuthorize: "selection_authorize",
				public.MethodOutsideDecisionSelectionRead:      "selection_read",
			}
			result := decisionClientCanonical(t, names[method]+"_response")
			if badResponse {
				var object map[string]json.RawMessage
				if err = json.Unmarshal(result, &object); err != nil {
					t.Fatal(err)
				}
				object["unexpected"] = json.RawMessage(`true`)
				return json.Marshal(object)
			}
			return result, nil
		}
		client := NewProtocolDecisionBackend(invoke)
		{
			var p public.OutsideDecisionContractParams
			if err := json.Unmarshal(decisionClientCanonical(t, "contract_request"), &p); err != nil {
				t.Fatal(err)
			}
			_, err := client.Contract(t.Context(), p)
			if (err != nil) != badResponse {
				t.Fatalf("contract: badResponse=%v err=%v", badResponse, err)
			}
			p.Version = 2
			before := calls
			if _, err = client.Contract(t.Context(), p); err == nil || calls != before {
				t.Fatal("invalid contract request reached wire")
			}
		}
		{
			var p public.OutsideDecisionContextParams
			if err := json.Unmarshal(decisionClientCanonical(t, "context_request"), &p); err != nil {
				t.Fatal(err)
			}
			_, err := client.Context(t.Context(), p)
			if (err != nil) != badResponse {
				t.Fatalf("context: badResponse=%v err=%v", badResponse, err)
			}
			p.Version = 2
			before := calls
			if _, err = client.Context(t.Context(), p); err == nil || calls != before {
				t.Fatal("invalid context request reached wire")
			}
		}
		{
			var p public.OutsideDecisionInventoryParams
			if err := json.Unmarshal(decisionClientCanonical(t, "inventory_request"), &p); err != nil {
				t.Fatal(err)
			}
			_, err := client.Inventory(t.Context(), p)
			if (err != nil) != badResponse {
				t.Fatalf("inventory: badResponse=%v err=%v", badResponse, err)
			}
			p.Version = 2
			before := calls
			if _, err = client.Inventory(t.Context(), p); err == nil || calls != before {
				t.Fatal("invalid inventory request reached wire")
			}
		}
		{
			var p public.OutsideDecisionPublishParams
			if err := json.Unmarshal(decisionClientCanonical(t, "publish_request"), &p); err != nil {
				t.Fatal(err)
			}
			_, err := client.Publish(t.Context(), p)
			if (err != nil) != badResponse {
				t.Fatalf("publish: badResponse=%v err=%v", badResponse, err)
			}
			p.Version = 2
			before := calls
			if _, err = client.Publish(t.Context(), p); err == nil || calls != before {
				t.Fatal("invalid publish request reached wire")
			}
		}
		{
			var p public.OutsideDecisionPublicationReadParams
			if err := json.Unmarshal(decisionClientCanonical(t, "publication_read_request"), &p); err != nil {
				t.Fatal(err)
			}
			_, err := client.PublicationRead(t.Context(), p)
			if (err != nil) != badResponse {
				t.Fatalf("publication_read: badResponse=%v err=%v", badResponse, err)
			}
			p.Version = 2
			before := calls
			if _, err = client.PublicationRead(t.Context(), p); err == nil || calls != before {
				t.Fatal("invalid publication_read request reached wire")
			}
		}
		{
			var p public.OutsideDecisionSelectionAuthorizeParams
			if err := json.Unmarshal(decisionClientCanonical(t, "selection_authorize_request"), &p); err != nil {
				t.Fatal(err)
			}
			_, err := client.SelectionAuthorize(t.Context(), p)
			if (err != nil) != badResponse {
				t.Fatalf("selection_authorize: badResponse=%v err=%v", badResponse, err)
			}
			p.Version = 2
			before := calls
			if _, err = client.SelectionAuthorize(t.Context(), p); err == nil || calls != before {
				t.Fatal("invalid selection_authorize request reached wire")
			}
		}
		{
			var p public.OutsideDecisionSelectionReadParams
			if err := json.Unmarshal(decisionClientCanonical(t, "selection_read_request"), &p); err != nil {
				t.Fatal(err)
			}
			_, err := client.SelectionRead(t.Context(), p)
			if (err != nil) != badResponse {
				t.Fatalf("selection_read: badResponse=%v err=%v", badResponse, err)
			}
			p.Version = 2
			before := calls
			if _, err = client.SelectionRead(t.Context(), p); err == nil || calls != before {
				t.Fatal("invalid selection_read request reached wire")
			}
		}
		if calls != 7 {
			t.Fatalf("wire methods=%d", calls)
		}
	}
}
func TestNativeOwnerOutageDoesNotFallback(t *testing.T) {
	calls := []string{}
	observer := NewProtocolDecisionObserver(func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		calls = append(calls, method)
		if method == public.MethodOutsideDecisionContract {
			return decisionClientCanonical(t, "contract_response"), nil
		}
		if method != public.MethodOutsideDecisionInventory {
			t.Fatalf("native inventory fell back to %s", method)
		}
		return nil, errors.New("owner unavailable")
	}, "/fixture")
	count, err := observer.CountPendingEscalations(t.Context())
	if err == nil || count != 0 || len(calls) != 2 {
		t.Fatalf("outage returned an authoritative count: %d/%v calls=%v", count, err, calls)
	}
}
