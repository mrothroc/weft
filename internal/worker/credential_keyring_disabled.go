//go:build weft_test_host || weft_worker_keychain_proof

package worker

// disabledKeyringBackend replaces the platform adapter in test hosts and proof
// builds. Those executables link no keychain library; reaching this backend
// means the guard was bypassed, so it stops with its own diagnostic.
type disabledKeyringBackend struct{}

const disabledKeyringDiagnostic = "worker_test_disabled_keychain_reached"

func newSystemKeyring() keyringPort { return disabledKeyringBackend{} }

func (disabledKeyringBackend) set(string, string, string) error { panic(disabledKeyringDiagnostic) }

func (disabledKeyringBackend) get(string, string) (string, error) { panic(disabledKeyringDiagnostic) }

func (disabledKeyringBackend) delete(string, string) error { panic(disabledKeyringDiagnostic) }
