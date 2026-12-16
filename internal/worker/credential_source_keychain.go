package worker

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

const (
	keychainCredentialService = "weft-worker"
	// The probe is outside the host ID prefix and contains a slash,
	// which worker files and default pointers reject.
	keychainProbeAccount = "weft-probe/keychain"

	// WorkerKeychainEnv disables OS keychain storage when set to "off".
	WorkerKeychainEnv = "WEFT_WORKER_KEYCHAIN"
)

type credentialDeleter interface {
	Delete() error
}

// KeychainCredentialSource stores worker credentials in the OS keychain.
type KeychainCredentialSource struct {
	WorkerID string
	Fallback Source

	// backend is a fixture-local port bound by unit tests; nil selects the
	// guarded OS keychain.
	backend keyringPort
}

var _ Source = KeychainCredentialSource{}

// NewKeychainCredentialSource returns a keychain-backed source, falling back
// when keychain use is disabled or unavailable.
func NewKeychainCredentialSource(workerID string, fallback Source) Source {
	return newKeychainCredentialSource(workerID, fallback, nil)
}

// newKeychainCredentialSource binds backend in place of the OS keychain. The
// off switch selects the file fallback only for the OS keychain: a bound
// fixture backend is not the operator's keychain.
func newKeychainCredentialSource(workerID string, fallback Source, backend keyringPort) Source {
	if fallback == nil {
		fallback = FileCredentialSource{WorkerID: workerID}
	}
	source := &KeychainCredentialSource{
		WorkerID: workerID,
		Fallback: fallback,
		backend:  backend,
	}
	if backend == nil && os.Getenv(WorkerKeychainEnv) == "off" {
		return fallback
	}
	if validateKeychainAccount(workerID) != nil {
		// Let the source report the invalid ID without probing or falling back.
		return source
	}
	if err := source.probe(); err != nil {
		slog.Warn("worker credential keychain unavailable, using file credential source", "error", err)
		if fallback != nil {
			return fallback
		}
	}
	return source
}

// Load reads and decodes the worker credential from the OS keychain.
func (s KeychainCredentialSource) Load() (Credential, error) {
	account := s.account()
	if err := validateKeychainAccount(account); err != nil {
		return Credential{}, err
	}
	if err := s.probe(); err != nil {
		return s.loadFallback(err)
	}

	raw, err := s.port().get(keychainCredentialService, account)
	if err != nil {
		if err == errKeyringNotFound {
			return Credential{}, fmt.Errorf("worker credential not found in keychain for worker %q", account)
		}
		return Credential{}, fmt.Errorf("load worker credential from keychain: %w", err)
	}

	var credential Credential
	if err := json.Unmarshal([]byte(raw), &credential); err != nil {
		return Credential{}, fmt.Errorf("decode worker credential from keychain: %w", err)
	}
	return credential, nil
}

// Save encodes and persists the worker credential to the OS keychain.
func (s KeychainCredentialSource) Save(credential Credential) error {
	if err := credential.Admit(); err != nil {
		return err
	}
	account := s.accountFor(credential)
	if err := validateKeychainAccount(account); err != nil {
		return err
	}
	if err := s.probe(); err != nil {
		return s.saveFallback(credential, err)
	}

	raw, err := json.Marshal(credential)
	if err != nil {
		return fmt.Errorf("encode worker credential for keychain: %w", err)
	}
	if err := s.port().set(keychainCredentialService, account, string(raw)); err != nil {
		return fmt.Errorf("save worker credential to keychain: %w", err)
	}
	return nil
}

// Delete removes the worker credential from the OS keychain.
func (s KeychainCredentialSource) Delete() error {
	account := s.account()
	if err := validateKeychainAccount(account); err != nil {
		return err
	}
	if err := s.probe(); err != nil {
		return s.deleteFallback(err)
	}

	if err := s.port().delete(keychainCredentialService, account); err != nil && err != errKeyringNotFound {
		return fmt.Errorf("delete worker credential from keychain: %w", err)
	}
	return nil
}

func validateKeychainAccount(account string) error {
	if strings.EqualFold(account, keychainProbeAccount) {
		return fmt.Errorf("worker ID is reserved for the keychain probe")
	}
	return nil
}

func (s KeychainCredentialSource) probe() error {
	port := s.port()
	if err := port.set(keychainCredentialService, keychainProbeAccount, "probe"); err != nil {
		return err
	}
	if _, err := port.get(keychainCredentialService, keychainProbeAccount); err != nil {
		return err
	}
	return port.delete(keychainCredentialService, keychainProbeAccount)
}

func (s KeychainCredentialSource) port() keyringPort {
	if s.backend != nil {
		return s.backend
	}
	return systemKeyring()
}

func (s KeychainCredentialSource) account() string {
	return s.WorkerID
}

func (s KeychainCredentialSource) accountFor(credential Credential) string {
	if s.WorkerID != "" {
		return s.WorkerID
	}
	return credential.WorkerID
}

func (s KeychainCredentialSource) loadFallback(probeErr error) (Credential, error) {
	if s.Fallback == nil {
		return Credential{}, fmt.Errorf("worker credential keychain unavailable: %w", probeErr)
	}
	slog.Warn("worker credential keychain unavailable, using file credential source", "error", probeErr)
	return s.Fallback.Load()
}

func (s KeychainCredentialSource) saveFallback(credential Credential, probeErr error) error {
	if s.Fallback == nil {
		return fmt.Errorf("worker credential keychain unavailable: %w", probeErr)
	}
	slog.Warn("worker credential keychain unavailable, using file credential source", "error", probeErr)
	return s.Fallback.Save(credential)
}

func (s KeychainCredentialSource) deleteFallback(probeErr error) error {
	if s.Fallback == nil {
		return fmt.Errorf("worker credential keychain unavailable: %w", probeErr)
	}
	deleter, ok := s.Fallback.(credentialDeleter)
	if !ok {
		return nil
	}
	slog.Warn("worker credential keychain unavailable, using file credential source", "error", probeErr)
	return deleter.Delete()
}
