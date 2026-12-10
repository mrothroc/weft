package worker

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestDefaultLoadChain_LoadsFromKeychain_AfterRegisterStyleSave exercises
// the exact scenario that was once regressed: register persists through the
// chain, then the daemon must load through the chain and find the credential —
// without WEFT_WORKER_CREDENTIAL ever being set.
func TestDefaultLoadChain_LoadsFromKeychain_AfterRegisterStyleSave(t *testing.T) {
	memory := newMemoryKeyring()
	t.Setenv(EnvCredentialVariable, "")
	if err := os.Unsetenv(EnvCredentialVariable); err != nil {
		t.Fatalf("unset %s: %v", EnvCredentialVariable, err)
	}

	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	const workerID = "worker-register-save-1"
	want := chainTestCredential(workerID)

	// Register-style save: through the same chain the daemon will read.
	registerChain := newDefaultLoadChain(workerID, "", memory)
	if err := registerChain.Save(want); err != nil {
		t.Fatalf("register-style Save: %v", err)
	}

	// Daemon-style load: a fresh chain instance with the same WorkerID
	// — proves there is no in-process state coupling the two sides.
	daemonChain := newDefaultLoadChain(workerID, "", memory)
	got, err := daemonChain.Load()
	if err != nil {
		t.Fatalf("daemon-style Load: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %#v, want %#v", got, want)
	}
}

// TestDefaultLoadChain_EnvOverrideWins proves the env var still
// short-circuits the chain so debug / CI flows do not depend on the
// keychain or the pointer file.
func TestDefaultLoadChain_EnvOverrideWins(t *testing.T) {
	memory := newMemoryKeyring()

	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	const workerID = "worker-env-override"
	keychainCred := chainTestCredential(workerID)
	keychainCred.AccessToken = "from-keychain-must-not-win"

	chain := newDefaultLoadChain(workerID, "", memory)
	if err := chain.Save(keychainCred); err != nil {
		t.Fatalf("seed keychain via Save: %v", err)
	}

	// Now drop a different credential into the env var. EnvSource.Save
	// is the right way to set it (matches production code).
	envCred := chainTestCredential(workerID)
	envCred.AccessToken = "from-env-must-win"
	envSrc := EnvSource{}
	t.Cleanup(func() { _ = envSrc.Delete() })
	if err := envSrc.Save(envCred); err != nil {
		t.Fatalf("seed env: %v", err)
	}

	got, err := chain.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.AccessToken != "from-env-must-win" {
		t.Fatalf("env override did not win: got %q", got.AccessToken)
	}
}

// TestDefaultLoadChain_FallsBackToFile_WhenKeychainUnavailable proves
// the file source acts as the keychain fallback so headless / CI hosts
// without a keychain can still register and start a daemon worker.
func TestDefaultLoadChain_FallsBackToFile_WhenKeychainUnavailable(t *testing.T) {
	memory := &memoryKeyring{items: map[string]string{}, err: errors.New("keychain unavailable")}
	t.Setenv(EnvCredentialVariable, "")
	if err := os.Unsetenv(EnvCredentialVariable); err != nil {
		t.Fatalf("unset %s: %v", EnvCredentialVariable, err)
	}

	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	const workerID = "worker-keychain-down"
	want := chainTestCredential(workerID)

	chain := newDefaultLoadChain(workerID, "", memory)
	if err := chain.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Sanity: the file source has the credential (proves Save did the
	// right thing under keychain failure).
	filePath := filepath.Join(homeDir, fileCredentialDir, workerID+".json")
	if _, err := os.Stat(filePath); err != nil {
		t.Fatalf("file fallback did not persist: %v", err)
	}

	got, err := chain.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %#v, want %#v", got, want)
	}
}

// TestDefaultLoadChain_LoadFails_WhenNothingPresent locks the
// actionable error message we surface to the operator. The wording
// must point them at `weft worker register`, otherwise they have no
// way to recover.
func TestDefaultLoadChain_LoadFails_WhenNothingPresent(t *testing.T) {
	memory := newMemoryKeyring()
	t.Setenv(EnvCredentialVariable, "")
	if err := os.Unsetenv(EnvCredentialVariable); err != nil {
		t.Fatalf("unset %s: %v", EnvCredentialVariable, err)
	}
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	chain := newDefaultLoadChain("worker-missing", "", memory)
	_, err := chain.Load()
	if err == nil {
		t.Fatal("Load() with nothing present succeeded, want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "worker credential not found") {
		t.Fatalf("error = %q, want to contain 'worker credential not found'", msg)
	}
}

// TestDefaultPointer_RoundTrip locks the WorkerID-discovery path the
// daemon uses to know which keychain account / file to load.
func TestDefaultPointer_RoundTrip(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	if got, err := ReadDefaultWorkerID(); err != nil || got != "" {
		t.Fatalf("ReadDefaultWorkerID() with no pointer = %q,%v, want \"\",nil", got, err)
	}

	const workerID = "worker-pointer-1"
	path, err := WriteDefaultWorkerID(workerID)
	if err != nil {
		t.Fatalf("WriteDefaultWorkerID: %v", err)
	}
	wantPath := filepath.Join(homeDir, fileCredentialDir, DefaultPointerFileName)
	if path != wantPath {
		t.Fatalf("WriteDefaultWorkerID path = %q, want %q", path, wantPath)
	}

	got, err := ReadDefaultWorkerID()
	if err != nil {
		t.Fatalf("ReadDefaultWorkerID: %v", err)
	}
	if got != workerID {
		t.Fatalf("ReadDefaultWorkerID = %q, want %q", got, workerID)
	}

	if err := DeleteDefaultWorkerID(); err != nil {
		t.Fatalf("DeleteDefaultWorkerID: %v", err)
	}
	if got, err := ReadDefaultWorkerID(); err != nil || got != "" {
		t.Fatalf("ReadDefaultWorkerID() after Delete = %q,%v, want \"\",nil", got, err)
	}
}

// TestDefaultPointer_RejectsInvalidWorkerID proves we never persist a
// pointer that would later cause the daemon to read a wrong file path.
func TestDefaultPointer_RejectsInvalidWorkerID(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	cases := []string{"", "worker/with/slash", "worker\\with\\backslash", "worker\nwith\nnewline"}
	for _, c := range cases {
		if _, err := WriteDefaultWorkerID(c); err == nil {
			t.Errorf("WriteDefaultWorkerID(%q) = nil, want error", c)
		}
	}
}

func chainTestCredential(workerID string) Credential {
	return Credential{
		AccessToken:       atOne,
		AccessTokenExpiry: time.Date(2026, 5, 1, 12, 30, 0, 0, time.UTC),
		RefreshToken:      rtOne,
		WorkerID:          workerID,
		Attributes:        map[string]string{"tenant_id": "tenant-chain"},
	}
}
