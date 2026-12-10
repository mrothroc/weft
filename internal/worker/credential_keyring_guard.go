package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"wefthq.dev/weft/internal/worker/workerscope"
)

// keyringPort is the narrow worker keychain surface. Every OS keychain effect
// reaches the platform through guardedSystemKeyring; unit fixtures bind their
// own in-memory port to a single source instead.
type keyringPort interface {
	set(service, account, secret string) error
	get(service, account string) (string, error)
	delete(service, account string) error
}

// errKeyringNotFound is the port's missing-item result, translated from the
// platform library so callers keep their load and delete handling.
var errKeyringNotFound = errors.New("worker credential keychain item not found")

const keychainRefusalDiagnostic = "worker_test_system_keychain_attempt"

// KeychainRefusal is the panic value raised when a test process reaches the
// OS keychain. It is an invariant failure, never keychain unavailability, so
// it cannot be converted into the ordinary file fallback.
type KeychainRefusal struct {
	Operation    string
	Service      string
	AccountClass string
	// ReceiptErr reports a failure to record the attempt in the gate receipt.
	ReceiptErr error
}

func (r *KeychainRefusal) Error() string {
	message := fmt.Sprintf("%s: a test process attempted keychain %s on %s (%s account); test packages must run under runtimeenv with %s=off",
		keychainRefusalDiagnostic, r.Operation, r.Service, r.AccountClass, WorkerKeychainEnv)
	if r.ReceiptErr != nil {
		message += fmt.Sprintf("; receipt not recorded: %v", r.ReceiptErr)
	}
	return message
}

// guardedSystemKeyring admits each platform operation. Outside test mode it
// delegates unchanged; in test mode it records and refuses before the platform
// library runs.
type guardedSystemKeyring struct {
	raw      keyringPort
	testMode func() bool
	receipt  func() string
}

func systemKeyring() keyringPort {
	return guardedSystemKeyring{raw: newSystemKeyring(), testMode: workerscope.TestMode, receipt: workerscope.Receipt}
}

func (g guardedSystemKeyring) set(service, account, secret string) error {
	g.admit("Set", service, account)
	return g.raw.set(service, account, secret)
}

func (g guardedSystemKeyring) get(service, account string) (string, error) {
	g.admit("Get", service, account)
	return g.raw.get(service, account)
}

func (g guardedSystemKeyring) delete(service, account string) error {
	g.admit("Delete", service, account)
	return g.raw.delete(service, account)
}

func (g guardedSystemKeyring) admit(operation, service, account string) {
	if !g.testMode() {
		return
	}
	refusal := &KeychainRefusal{Operation: operation, Service: service, AccountClass: accountClass(account)}
	if path := g.receipt(); path != "" {
		refusal.ReceiptErr = recordRefusal(path, refusal)
	}
	panic(refusal)
}

func accountClass(account string) string {
	if account == keychainProbeAccount {
		return "probe"
	}
	return "worker"
}

// recordRefusal appends one bounded record to the receipt the gate wrapper
// created. It never creates the file, and the record carries no account value.
// Accepted limit: test code could truncate the receipt file itself. Detection
// trusts the test code not to do that; prevention does not depend on it, since
// the refusal happens before the platform library runs either way.
func recordRefusal(path string, refusal *KeychainRefusal) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("receipt %s is not a regular file", path)
	}
	line, err := json.Marshal(map[string]any{
		"diagnostic":    keychainRefusalDiagnostic,
		"pid":           os.Getpid(),
		"operation":     refusal.Operation,
		"service":       refusal.Service,
		"account_class": refusal.AccountClass,
	})
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	return err
}
