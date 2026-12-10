package worker

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestKeychainCredentialSourceRoundTrip(t *testing.T) {
	source := &KeychainCredentialSource{WorkerID: "worker-keychain-round-trip", backend: newMemoryKeyring()}
	want := keychainTestCredential("worker-keychain-round-trip")

	if err := source.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := source.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %#v, want %#v", got, want)
	}
}

func TestKeychainCredentialSourceDeleteRemovesEntry(t *testing.T) {
	source := &KeychainCredentialSource{WorkerID: "worker-keychain-delete", backend: newMemoryKeyring()}
	if err := source.Save(keychainTestCredential("worker-keychain-delete")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := source.Delete(); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	_, err := source.Load()
	if err == nil {
		t.Fatal("Load after Delete succeeded, want error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Load after Delete error = %v, want not found", err)
	}
}

func TestKeychainCredentialSourceFallsBackWhenProbeFails(t *testing.T) {
	probeErr := errors.New("keychain probe failed")
	fallback := &memoryCredentialSource{}
	source := &KeychainCredentialSource{
		WorkerID: "worker-keychain-fallback",
		Fallback: fallback,
		backend:  &memoryKeyring{items: map[string]string{}, err: probeErr},
	}
	want := keychainTestCredential("worker-keychain-fallback")

	if err := source.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if fallback.saveCalls != 1 {
		t.Fatalf("fallback save calls = %d, want 1", fallback.saveCalls)
	}

	got, err := source.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback Load() = %#v, want %#v", got, want)
	}

	if err := source.Delete(); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := fallback.Load(); err == nil {
		t.Fatal("fallback Load after Delete succeeded, want error")
	}
}

func TestNewKeychainCredentialSourceFallsBackWhenProbeFails(t *testing.T) {
	fallback := &memoryCredentialSource{}
	source := newKeychainCredentialSource("worker-keychain-constructor-fallback", fallback,
		&memoryKeyring{items: map[string]string{}, err: errors.New("keychain unavailable")})
	if source != fallback {
		t.Fatalf("NewKeychainCredentialSource() = %T, want fallback", source)
	}
}

func keychainTestCredential(workerID string) Credential {
	return Credential{
		AccessToken:       atOne,
		AccessTokenExpiry: time.Date(2026, 5, 1, 12, 30, 0, 0, time.UTC),
		RefreshToken:      rtOne,
		WorkerID:          workerID,
		Attributes:        map[string]string{"tenant_id": "tenant-keychain"},
	}
}

type memoryCredentialSource struct {
	credential Credential
	saved      bool
	saveCalls  int
}

func (s *memoryCredentialSource) Load() (Credential, error) {
	if !s.saved {
		return Credential{}, errors.New("credential not found")
	}
	return s.credential, nil
}

func (s *memoryCredentialSource) Save(credential Credential) error {
	s.credential = credential
	s.saved = true
	s.saveCalls++
	return nil
}

func (s *memoryCredentialSource) Delete() error {
	s.credential = Credential{}
	s.saved = false
	return nil
}
