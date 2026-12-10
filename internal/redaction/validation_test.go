package redaction

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSecretAdmissionMinimumAndReservedAtoms(t *testing.T) {
	for _, value := range []string{"", "tiny", "[REDACTED]", "x[REDACTED]y", "CTED]xyz", "abcdefg[", "[stdout]", "engine.stdout", "abcdef |tail"} {
		t.Run(value, func(t *testing.T) {
			err := ValidateSecret(value)
			var unsafe *UnsafeSecretError
			if !errors.As(err, &unsafe) {
				t.Fatalf("missing typed refusal")
			}
			if value != "" && strings.Contains(err.Error(), value) {
				t.Fatal("refusal disclosed value")
			}
		})
	}
	for _, value := range []string{"abcdefgh", "envlrrandom-reference", "overlap-credential-value"} {
		if err := ValidateSecret(value); err != nil {
			t.Fatal(err)
		}
	}
}
func TestUnsafeSecretDiagnostic(t *testing.T) {
	err := ValidateSecret("short")
	if err == nil || err.Error() != "INVALID_PARAMS: unsafe_secret (too_short): configured secrets must contain at least 8 bytes. Unset an unused secret or replace it with a supported provider-issued value; do not pad it." {
		t.Fatalf("wrong diagnostic: %v", err)
	}
}

func TestValidateGeneratedOriginalAndEncodedUnion(t *testing.T) {
	secret := "line\"\ncredential"
	m := New(secret)
	if err := ValidateMetadata(m, struct{ Value string }{secret}); err == nil {
		t.Fatal("original escaped value admitted")
	}
	for cut := 0; cut < 2048; cut += 31 {
		m := New(strings.Repeat("q", 2048))
		value := strings.Repeat("_", cut) + strings.Repeat("q", 2048) + "end"
		if err := ValidateGenerated(m, value); err == nil {
			t.Fatalf("cross-window occurrence missed at %d", cut)
		}
	}
}
func TestGeneratedAdmissionPrecedesInventoryAck(t *testing.T) {
	const value = "published-generated-identity-for-admission-test"
	var inventory Inventory
	if err := inventory.AdmitForGenerated([]string{value}, "safe-credential-control"); err != nil {
		t.Fatal(err)
	}
	err := inventory.Admit(value)
	var unsafe *UnsafeSecretError
	if !errors.As(err, &unsafe) || len(inventory.Values()) != 1 {
		t.Fatalf("generated-identity admission bypassed: %v", err)
	}
	var fresh Inventory
	if err := fresh.AdmitForGenerated([]string{value}, value); !errors.As(err, &unsafe) || len(fresh.Values()) != 0 {
		t.Fatalf("non-atomic generated admission: %v", err)
	}
}

func TestGeneratedAdmissionContainmentAndEscaping(t *testing.T) {
	for _, test := range []struct {
		secret    string
		generated []string
	}{
		{"worker-hostname", []string{"worker-hostname-a1b2c3d4.log"}},
		{"runtime-segment", []string{"/pool/runtime-segment/worker.json.tmp"}},
		{"credential\"\ncanary", []string{"credential\"\ncanary", `"credential\"\ncanary"`}},
		{`"worker_id": "x"`, []string{`{"worker_id": "x"}`}},
	} {
		var inventory Inventory
		err := inventory.AdmitForGenerated(test.generated, test.secret)
		var unsafe *UnsafeSecretError
		if !errors.As(err, &unsafe) || len(inventory.Values()) != 0 {
			t.Fatalf("collision received admission: %v", err)
		}
		if strings.Contains(err.Error(), test.secret) {
			t.Fatal("refusal disclosed configured value")
		}
	}
}

func TestRefusedAdmissionBarrierDoesNotAuthorizeGeneratedOutput(t *testing.T) {
	Issued.mu.Lock()
	savedValues := append([]string(nil), Issued.values...)
	savedBytes := Issued.bytes
	savedMatcher := Issued.matcher
	savedGenerated := append([]string(nil), Issued.generated...)
	savedScopes := map[string][]string{}
	for owner, scope := range Issued.generatedScopes {
		savedScopes[owner] = append([]string(nil), scope...)
	}
	savedGeneratedBytes := Issued.generatedBytes
	savedSeen := map[string]bool{}
	for value, seen := range Issued.seen {
		savedSeen[value] = seen
	}
	Issued.values, Issued.bytes, Issued.matcher = nil, 0, nil
	Issued.generated, Issued.generatedScopes, Issued.generatedBytes, Issued.seen = nil, nil, 0, nil
	Issued.mu.Unlock()
	t.Cleanup(func() {
		Issued.mu.Lock()
		Issued.values, Issued.bytes, Issued.matcher = savedValues, savedBytes, savedMatcher
		Issued.generated, Issued.generatedScopes, Issued.generatedBytes, Issued.seen = savedGenerated, savedScopes, savedGeneratedBytes, savedSeen
		Issued.mu.Unlock()
	})
	if err := Issued.AdmitForGenerated([]string{"existing-generated-scope-0001"}); err != nil {
		t.Fatal(err)
	}
	Issued.mu.RLock()
	beforeGenerated := append([]string(nil), Issued.generated...)
	beforeBytes := Issued.generatedBytes
	Issued.mu.RUnlock()

	refusal := errors.New("admission barrier refused")
	restore := InstallAdmissionBarrier(func([]string) error { return refusal })
	t.Cleanup(restore)

	err := Issued.AdmitForGenerated([]string{"refused-generated-scope-0002"}, "refused-barrier-credential-0001")
	if !errors.Is(err, refusal) {
		t.Fatalf("expected barrier refusal, got %v", err)
	}
	Issued.mu.RLock()
	afterGenerated := append([]string(nil), Issued.generated...)
	afterBytes := Issued.generatedBytes
	Issued.mu.RUnlock()
	if !reflect.DeepEqual(afterGenerated, beforeGenerated) || afterBytes != beforeBytes {
		t.Fatalf("refused admission authorized generated output: before=%v/%d after=%v/%d", beforeGenerated, beforeBytes, afterGenerated, afterBytes)
	}
}

func TestCaptureInitialRegistrationIsAtomic(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var calls atomic.Int32
	type installed struct {
		restore func()
		err     error
	}
	done := make(chan installed, 1)
	go func() {
		restore, e := InstallCaptureAdmissionBarrier(func([]string) error {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return nil
		})
		done <- installed{restore, e}
	}()
	defer func() {
		unblock()
		r := <-done
		if r.restore != nil {
			r.restore()
		}
	}()
	<-entered
	admitted := make(chan error, 1)
	go func() { admitted <- Issued.Admit("atomic-capture-epoch-credential-1549") }()
	select {
	case e := <-admitted:
		t.Fatalf("credential admitted while capture has an unacknowledged snapshot: %v", e)
	case <-time.After(30 * time.Millisecond):
	}
	unblock()
	select {
	case e := <-admitted:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("credential admission stuck after initial ACK")
	}
	if calls.Load() != 2 {
		t.Fatal("concurrent credential bypassed installed capture admission")
	}
}

func TestGeneratedScopeReplacementPreservesPinsAndSecrets(t *testing.T) {
	inv := &Inventory{}
	if err := inv.AdmitForGenerated([]string{"fixed-startup-worker-identity"}, "credential-version-0001"); err != nil {
		t.Fatal(err)
	}
	if err := inv.ReplaceGeneratedScope("log", []string{"live-generation-value-0001"}); err != nil {
		t.Fatal(err)
	}
	if err := inv.Admit("live-generation-value-0001"); err == nil {
		t.Fatal("live generation admitted as secret")
	}
	if err := inv.ReplaceGeneratedScope("log", []string{"live-generation-value-0002"}); err != nil {
		t.Fatal(err)
	}
	if err := inv.Admit("live-generation-value-0001"); err != nil {
		t.Fatal("retired scope was not replaced", err)
	}
	if err := inv.Admit("fixed-startup-worker-identity"); err == nil {
		t.Fatal("scope replacement discarded startup pin")
	}
	if err := inv.ReplaceGeneratedScope("log", []string{"credential-version-0001"}); err == nil {
		t.Fatal("scope replacement discarded a credential version")
	}
	if err := inv.Admit("live-generation-value-0002"); err == nil {
		t.Fatal("failed scope replacement lost its previous protection")
	}
}
