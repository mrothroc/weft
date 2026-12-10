package cli

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// writeJSONResponse writes a JSON-encoded body with the given status. Shared by
// the daemon worker / lock test suites that stand up httptest servers.
func writeJSONResponse(t *testing.T, w http.ResponseWriter, status int, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Fatalf("json encode response: %v", err)
	}
}

// waitFor polls cond until it returns true or the timeout elapses, failing the
// test on timeout. Used by worker-loop tests that assert eventual state.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for condition")
}
