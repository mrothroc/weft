package adhoclease_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestIssuerContextProductionWALVerificationOnly(t *testing.T) {
	f := newFixture(t)
	expected, err := f.store.ReferenceBootstrapForKey(t.Context(), "provider", "")
	if err != nil {
		t.Fatal(err)
	}
	witness := filepath.Join(f.config.IssuerDirectory, "witness.json")
	before, err := os.ReadFile(witness)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := reader.ReferenceBootstrapForKey(t.Context(), "provider", "")
	if closeErr := reader.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, got) {
		t.Fatal("inspection differs from attached issuer")
	}
	after, err := os.ReadFile(witness)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("export changed witness")
	}
}

func TestIssuerContextClosedProductionWAL(t *testing.T) {
	f := newFixture(t)
	expected, err := f.store.ReferenceBootstrapForKey(t.Context(), "provider", "")
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	if err = f.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("production mode %s: %v", mode, err)
	}
	if err = f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(f.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := reader.ReferenceBootstrapForKey(t.Context(), "provider", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = reader.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(f.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("inspection changed main DB bytes")
	}
	want, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, got) {
		t.Fatal("closed WAL issuer changed")
	}
}

func TestIssuerContextPreparedWitnessRefusal(t *testing.T) {
	f := newFixture(t)
	f.grant(t)
	path := filepath.Join(f.config.IssuerDirectory, "witness.json")
	previous, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.RotateReferenceIssuer(t.Context()); err == nil {
		t.Fatal("live grant failed to block rotation")
	}
	next, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var oldRecord, newRecord map[string]json.RawMessage
	if err = json.Unmarshal(previous, &oldRecord); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(next, &newRecord); err != nil {
		t.Fatal(err)
	}
	prepared, err := json.Marshal(map[string]json.RawMessage{"version": json.RawMessage(`1`), "state": json.RawMessage(`"prepared"`), "head": oldRecord["head"], "target": newRecord["head"]})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, prepared, 0600); err != nil {
		t.Fatal(err)
	}
	var before []byte
	if err = f.db.QueryRow(`SELECT head FROM adhoc_continuity WHERE id=1`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reader.ReferenceBootstrapForKey(t.Context(), "provider", "")
	var typed interface{ ErrorKind() string }
	if !errors.As(err, &typed) || typed.ErrorKind() != "adhoc_issuer_context_recovery_required" {
		t.Fatal("prepared witness did not return typed recovery-required")
	}
	if err = reader.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(prepared, after) {
		t.Fatal("export finalized prepared witness")
	}
	var head []byte
	if err = f.db.QueryRow(`SELECT head FROM adhoc_continuity WHERE id=1`).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, head) {
		t.Fatal("export changed logical authority head")
	}
}

func TestIssuerContextConcurrentAuthorityWriter(t *testing.T) {
	f := newFixture(t)
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 6; i++ {
			if err := f.store.RotateReferenceIssuer(ctx); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	successes := 0
	for i := 0; i < 10; i++ {
		if _, err := reader.ReferenceBootstrapForKey(ctx, "provider", ""); err == nil {
			successes++
		}
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("inspection disturbed concurrent authority writer")
	}
	// Reader remains open: an idle export handle must not retain a transaction.
	current, err := reader.ReferenceBootstrapForKey(ctx, "provider", "")
	if err != nil {
		t.Fatal(err)
	}
	want, err := f.store.ReferenceBootstrapForKey(ctx, "provider", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("inspection ignored committed WAL epoch")
	}
	if successes == 0 {
		t.Fatal("all concurrent export reads refused")
	}
	var epochs int
	if err = f.db.QueryRow(`SELECT count(*) FROM adhoc_issuer_epochs`).Scan(&epochs); err != nil || epochs != 7 {
		t.Fatalf("writer commits lost: %d %v", epochs, err)
	}
}

func TestIssuerContextRefusesPreparedUnchanged(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.config.IssuerDirectory, "witness.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["state"] = json.RawMessage(`"enrolling"`)
	// Use the genuine genesis head so this is a valid unfinished enrollment.
	changed, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), f.config)
	if err == nil {
		_, err = reader.ReferenceBootstrapForKey(t.Context(), "provider", "")
		if closeErr := reader.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	var typed interface{ ErrorKind() string }
	if !errors.As(err, &typed) || typed.ErrorKind() != "adhoc_issuer_context_recovery_required" {
		t.Fatal("unfinished witness did not return typed recovery-required")
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(changed, after) {
		t.Fatal("inspection finalized witness")
	}
}
