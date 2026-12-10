package daemonproto

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// TestWorkerOperatorWireUsesScopeID proves the worker-operator stdio wire
// carries the neutral scope_id key on the request params and list entry, that
// scope_id is omitempty, and that the minted-credential response decodes its
// scope from scope_id and back-fills it into the worker credential. This is the
// operator-wire round-trip guard for the scope_id rename: a host<->plugin key
// drift would fail here. Absence of any provider key is enforced by the
// exact-key-set assertions below (and the pinned key sets in wire_pin_test.go).
func TestWorkerOperatorWireUsesScopeID(t *testing.T) {
	t.Run("request/list params emit scope_id with the pinned key set", func(t *testing.T) {
		cases := []struct {
			in       any
			wantKeys []string
		}{
			{WorkerMintCredentialParams{WorkerID: "w", ScopeID: "s"}, []string{"scope_id", "worker_id"}},
			{WorkerRefreshStoredParams{WorkerID: "w", RefreshToken: "r", ScopeID: "s"}, []string{"refresh_token", "scope_id", "worker_id"}},
			{WorkerListItem{WorkerID: "w", ScopeID: "s"}, []string{"scope_id", "worker_id"}},
		}
		for _, tc := range cases {
			raw, err := json.Marshal(tc.in)
			if err != nil {
				t.Fatalf("marshal %T: %v", tc.in, err)
			}
			var m map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal %T wire: %v", tc.in, err)
			}
			if string(m["scope_id"]) != `"s"` {
				t.Errorf("%T scope_id = %s, want \"s\"", tc.in, m["scope_id"])
			}
			got := keysOf(m)
			if strings.Join(got, ",") != strings.Join(tc.wantKeys, ",") {
				t.Errorf("%T key set = %v, want exactly %v", tc.in, got, tc.wantKeys)
			}
		}
	})

	t.Run("scope_id is omitempty", func(t *testing.T) {
		raw, err := json.Marshal(WorkerMintCredentialParams{WorkerID: "w"})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(raw), "scope_id") {
			t.Errorf("empty scope wire = %s, want no scope_id key", raw)
		}
	})

	t.Run("minted credential decodes scope from scope_id", func(t *testing.T) {
		payload := `{"credential":{
			"access_token":"a",
			"access_token_expiry":"2026-06-13T12:00:00Z",
			"refresh_token":"r",
			"worker_id":"w",
			"scope_id":"s"
		}}`
		var result WorkerMintCredentialResult
		if err := json.Unmarshal([]byte(payload), &result); err != nil {
			t.Fatalf("unmarshal mint result: %v", err)
		}
		if got := result.Credential.GetScope(); got != "s" {
			t.Fatalf("decoded scope = %q, want s (back-filled from scope_id)", got)
		}
	})
}

func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
