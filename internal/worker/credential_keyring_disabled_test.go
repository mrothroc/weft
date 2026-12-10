//go:build weft_test_host || weft_worker_keychain_proof

package worker

import "testing"

// TestDisabledAdapterStopsWithItsOwnDiagnostic covers the build where the
// platform keychain library is absent: even a bypassed guard reaches only a
// backend that stops, never one that touches the OS.
func TestDisabledAdapterStopsWithItsOwnDiagnostic(t *testing.T) {
	for name, call := range map[string]func(keyringPort){
		"set":    func(k keyringPort) { _ = k.set(keychainCredentialService, keychainProbeAccount, "probe") },
		"get":    func(k keyringPort) { _, _ = k.get(keychainCredentialService, keychainProbeAccount) },
		"delete": func(k keyringPort) { _ = k.delete(keychainCredentialService, keychainProbeAccount) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if value := recover(); value != disabledKeyringDiagnostic {
					t.Fatalf("recovered %v, want %s", value, disabledKeyringDiagnostic)
				}
			}()
			call(newSystemKeyring())
		})
	}
}
