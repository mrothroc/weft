//go:build !weft_test_host && !weft_worker_keychain_proof

package worker

import "github.com/zalando/go-keyring"

// systemKeyringBackend is the only importer of the platform keychain library.
// It delegates and translates; admission lives in guardedSystemKeyring.
type systemKeyringBackend struct{}

func newSystemKeyring() keyringPort { return systemKeyringBackend{} }

func (systemKeyringBackend) set(service, account, secret string) error {
	return translate(keyring.Set(service, account, secret))
}

func (systemKeyringBackend) get(service, account string) (string, error) {
	secret, err := keyring.Get(service, account)
	return secret, translate(err)
}

func (systemKeyringBackend) delete(service, account string) error {
	return translate(keyring.Delete(service, account))
}

func translate(err error) error {
	if err == keyring.ErrNotFound {
		return errKeyringNotFound
	}
	return err
}
