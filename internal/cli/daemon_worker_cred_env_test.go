package cli

import (
	"encoding/json"
	"testing"

	workercred "wefthq.dev/weft/internal/worker"
)

// TestMarshalRemoteWorkerCredentialEnv_ScopeID proves the credential the host
// hands a spawned remote worker via WEFT_WORKER_CREDENTIAL carries the neutral
// top-level scope_id (never the provider tenant_id), including when the source
// credential stored its scope under the legacy attributes key (GetScope
// migration read).
func TestMarshalRemoteWorkerCredentialEnv_ScopeID(t *testing.T) {
	t.Run("scope from scope_id attribute", func(t *testing.T) {
		var cred workercred.Credential
		cred.WorkerID = "wkr-1"
		cred.AccessToken = "a"
		cred.RefreshToken = "r"
		cred.SetScope("scope-1")
		assertEnvScopeID(t, cred, "scope-1")
	})

	t.Run("scope from legacy attributes key", func(t *testing.T) {
		cred := workercred.Credential{
			WorkerID:     "wkr-1",
			AccessToken:  "access-fixture-token",
			RefreshToken: "refresh-fixture-token",
			Attributes:   map[string]string{legacyScopeAttributeKey: "scope-legacy"},
		}
		assertEnvScopeID(t, cred, "scope-legacy")
	})
}

// legacyScopeAttributeKey is the pre-cutover attributes key; a legacy stored
// credential resolves its scope through it (GetScope migration read).
const legacyScopeAttributeKey = "tenant_id"

func assertEnvScopeID(t *testing.T, cred workercred.Credential, want string) {
	t.Helper()
	raw, err := marshalRemoteWorkerCredentialEnv(cred)
	if err != nil {
		t.Fatalf("marshalRemoteWorkerCredentialEnv: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal env credential: %v", err)
	}
	if got := string(m["scope_id"]); got != `"`+want+`"` {
		t.Errorf("scope_id = %s, want %q", got, want)
	}
	if _, ok := m[legacyScopeAttributeKey]; ok {
		t.Errorf("env credential must not carry the provider key %q: %s", legacyScopeAttributeKey, raw)
	}
}
