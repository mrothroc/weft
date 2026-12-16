package worker

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/workerscope"
)

func TestKeychainProbePreservesWorkerCredentials(t *testing.T) {
	if strings.HasPrefix(keychainProbeAccount, workerscope.ProductionStablePrefix) ||
		validateFileCredentialWorkerID(keychainProbeAccount) == nil || validateDefaultPointerWorkerID(keychainProbeAccount) == nil {
		t.Errorf("probe account %q overlaps the worker ID namespace", keychainProbeAccount)
	}
	scoped, err := workerscope.StableWorkerID()
	if err != nil {
		t.Fatal(err)
	}
	const host = workerscope.ProductionStablePrefix + "probe"
	const child = ".root-4c75391f9e8db37b"
	for _, id := range []string{
		host, host + child, scoped, scoped + child, workerscope.ProductionStablePrefix + "localhost", "custom",
	} {
		t.Run(id, func(t *testing.T) {
			ring := newMemoryKeyring()
			const other = keychainCredentialService + "/another-worker"
			ring.items[other] = "unchanged"
			key := keychainCredentialService + "/" + id
			want := keychainTestCredential(id)
			raw, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			ring.items[key] = string(raw)
			source := newKeychainCredentialSource(id, nil, ring)
			if ring.items[key] != string(raw) {
				t.Fatalf("constructor changed worker credential: %v", ring.calls)
			}
			got, err := source.Load()
			if err != nil || !reflect.DeepEqual(got, want) || ring.items[key] != string(raw) {
				t.Fatalf("Load did not preserve credential: %v, calls %v", err, ring.calls)
			}
			want.AccessTokenExpiry = want.AccessTokenExpiry.Add(time.Hour)
			if err := (KeychainCredentialSource{backend: ring}).Save(want); err != nil {
				t.Fatal(err)
			}
			got, err = source.Load()
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Load after unbound Save failed: %v", err)
			}
			if err := source.Delete(); err != nil || len(ring.items) != 1 || ring.items[other] != "unchanged" {
				t.Fatalf("Delete did not remove only its target: %v, calls %v", err, ring.calls)
			}
		})
	}
}

func TestKeychainProbeIgnoresLegacyAccount(t *testing.T) {
	const old = "weft-worker-probe"
	const key = keychainCredentialService + "/" + old
	const legacy = `{"worker_id":"weft-worker-probe","tenant_id":"old-scope","access_token":"legacy-worker-token"}`
	t.Setenv(EnvCredentialVariable, "")
	for _, tc := range []struct{ name, raw string }{
		{"credential", legacy}, {"sentinel", "probe"}, {"unknown", "probe "}, {"absent", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ring := newMemoryKeyring()
			if tc.raw != "" {
				ring.items[key] = tc.raw
			}
			newDefaultLoadChain("other", "", ring)
			wantCalls := []string{"Set " + keychainProbeAccount, "Get " + keychainProbeAccount, "Delete " + keychainProbeAccount}
			if !slices.Equal(ring.calls, wantCalls) || ring.items[key] != tc.raw {
				t.Fatalf("unrelated constructor disturbed legacy account: %v", ring.calls)
			}
			chain := newDefaultLoadChain(old, "", ring)
			got, err := chain.Load()
			if tc.raw == legacy {
				if err != nil || got.WorkerID != old || got.GetScope() != "old-scope" {
					t.Fatalf("legacy credential unavailable: %v", err)
				}
			} else if err == nil {
				t.Fatal("unexpected credential without a mirror")
			}
			if tc.raw == "probe" {
				want := keychainTestCredential(old)
				if err := chain.fileSource.Save(want); err != nil {
					t.Fatal(err)
				}
				if got, err := chain.Load(); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("file mirror unavailable: %v", err)
				}
			}
			if ring.items[key] != tc.raw || slices.Contains(ring.calls, "Set "+old) || slices.Contains(ring.calls, "Delete "+old) {
				t.Fatalf("legacy account modified: %v", ring.calls)
			}
		})
	}
}

func TestKeychainRefusesReservedAccountBeforeProbing(t *testing.T) {
	for _, id := range []string{"weft-probe/keychain", "WEFT-PROBE/KEYCHAIN"} {
		t.Run(id, func(t *testing.T) {
			ring := newMemoryKeyring()
			source := newKeychainCredentialSource(id, &memoryCredentialSource{}, ring)
			_, loadErr := source.Load()
			saveErr := source.Save(keychainTestCredential("other"))
			deleteErr := source.Delete()
			unboundErr := (KeychainCredentialSource{backend: ring}).Save(keychainTestCredential(id))
			if loadErr == nil || saveErr == nil || deleteErr == nil || unboundErr == nil || len(ring.calls) != 0 {
				t.Fatalf("reserved account: Load %v, Save %v, Delete %v, unbound Save %v, calls %v",
					loadErr, saveErr, deleteErr, unboundErr, ring.calls)
			}
		})
	}
}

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
	for _, op := range []string{"Set", "Get", "Delete"} {
		t.Run(op, func(t *testing.T) {
			const key = keychainCredentialService + "/weft-worker-probe"
			ring := newMemoryKeyring()
			ring.items[key] = "unchanged"
			ring.failOp, ring.err = op, errors.New("keychain unavailable")
			fallback := &memoryCredentialSource{}
			if newKeychainCredentialSource("other", fallback, ring) != fallback || ring.items[key] != "unchanged" {
				t.Fatalf("expected fallback with worker entry intact: %v", ring.calls)
			}
		})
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
