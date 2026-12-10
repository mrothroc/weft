//go:build unix

package processtest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func TestAdhocEnrollConcurrentLazyOwner(t *testing.T) {
	cliartifact.ParallelProcess(t)
	binary := buildEnrollmentOverlay(t)
	for _, ownerFirst := range []bool{false, true} {
		name := "enroll-first"
		if ownerFirst {
			name = "lazy-first"
		}
		t.Run(name, func(t *testing.T) {
			f := newEnrollmentFixtureExplicit(t)
			if err := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			barrier := filepath.Join(t.TempDir(), "lock")
			hold := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.LazyOwnerHold, Path: barrier}
			wait := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.LazyOwnerWait, Path: barrier + ".waiting"}
			firstFault, secondFault := hold, wait
			if ownerFirst {
				firstFault, secondFault = wait, hold
			}
			first := f.faultChild(t, firstFault, "enroll-cli", "adhoc", "enroll", "--root", f.root, "--json")
			second := f.faultChild(t, secondFault, "enroll-owner", f.root)
			if ownerFirst {
				first, second = second, first
			}
			var firstOut, secondOut, firstDiag, secondDiag bytes.Buffer
			first.Stdout = &firstOut
			first.Stderr = &firstDiag
			second.Stdout = &secondOut
			second.Stderr = &secondDiag
			if err := first.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = first.Process.Kill(); _ = first.Wait() })
			deadline := time.After(10 * time.Second)
		waiting:
			for {
				if _, err := os.Stat(barrier + ".ready"); err == nil {
					break
				}
				select {
				case <-deadline:
					t.Fatal("native lock readiness not reached")
				case <-time.After(5 * time.Millisecond):
					continue waiting
				}
			}
			if err := second.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = second.Process.Kill(); _ = second.Wait() })
			waitingDeadline := time.After(10 * time.Second)
			for {
				if _, err := os.Stat(barrier + ".waiting"); err == nil {
					break
				}
				select {
				case <-waitingDeadline:
					t.Fatal("second process did not reach retained native lock")
				case <-time.After(5 * time.Millisecond):
				}
			}
			if err := os.WriteFile(barrier+".release", []byte("release"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := first.Wait(); err != nil {
				t.Fatalf("first: %v %s", err, firstDiag.String())
			}
			secondErr := second.Wait()
			if secondErr != nil {
				if !ownerFirst || secondOut.Len() != 0 || !json.Valid(secondDiag.Bytes()) || (!bytes.Contains(secondDiag.Bytes(), []byte("adhoc_enrollment_recovery_required")) && !bytes.Contains(secondDiag.Bytes(), []byte("adhoc_enrollment_unavailable"))) {
					t.Fatalf("unexpected second refusal: %v %s", secondErr, secondDiag.String())
				}
				t.Log("read-only waiter refused bounded contention; checking retry convergence")
			}
			snapshot := f.enrollFault(t, enrollmenttest.OrdinaryFault{})
			outputs := [][]byte{firstOut.Bytes()}
			if secondErr == nil {
				outputs = append(outputs, secondOut.Bytes())
			}
			for _, raw := range outputs {
				var value struct {
					IssuerID    string `json:"issuer_id"`
					IssuerEpoch string `json:"issuer_epoch"`
					Keys        map[string]struct {
						IssuerID    string `json:"issuer_id"`
						IssuerEpoch string `json:"issuer_epoch"`
					} `json:"keys"`
				}
				if err := json.Unmarshal(raw, &value); err != nil {
					t.Fatal(err)
				}
				if len(value.Keys) > 0 {
					for _, key := range value.Keys {
						value.IssuerID, value.IssuerEpoch = key.IssuerID, key.IssuerEpoch
					}
				}
				if value.IssuerID != snapshot.IssuerID || value.IssuerEpoch != snapshot.IssuerEpoch {
					t.Fatal("serialized enrollment and lazy owner diverged")
				}
			}
			cfg := enrollmentConfigExplicit(t, f.inputs, f.root)
			keys, err := filepath.Glob(filepath.Join(cfg.IssuerDirectory, "*.key"))
			if err != nil || len(keys) != 1 {
				t.Fatal("race allocated more than one issuer key")
			}
		})
	}
}

func TestAdhocEnrollRotationHandoffPinsJournal(t *testing.T) {
	cliartifact.ParallelProcess(t)
	f := newEnrollmentFixtureExplicit(t)
	cfg := f.seed(t)
	before := enrollmentFiles(t, cfg.IssuerDirectory)
	identity, err := os.Stat(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	binary := buildEnrollmentOverlay(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	out, diag, err := f.invokeFault(t, enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.JournalSwap}, "--rotate")
	enrollmentKind(t, out, diag, err, "adhoc_reference_journal_rollback")
	replaced, err := os.Stat(cfg.Path)
	if err != nil || os.SameFile(identity, replaced) {
		t.Fatal("journal replacement control did not reach handoff")
	}
	if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.IssuerDirectory)) {
		t.Fatal("handoff replacement rotated or reset trust")
	}
}

func TestAdhocEnrollOwnedDescriptor(t *testing.T) {
	cliartifact.ParallelProcess(t)
	f := newEnrollmentFixtureExplicit(t)
	cfg := f.seed(t)
	binary := buildEnrollmentOverlay(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	f.enrollFault(t, enrollmenttest.OrdinaryFault{})
	before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
	out, diag, err := f.invokeFault(t, enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.ForeignWitness})
	enrollmentKind(t, out, diag, err, "adhoc_reference_journal_rollback")
	if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
		t.Fatal("foreign-owner refusal adopted or repaired state")
	}
	t.Run("selection_is_per_launch", func(t *testing.T) {
		parent := f.inputs.Environ()
		selected := newEnrollmentFixtureExplicit(t, f.inputs)
		selected.seed(t)
		sibling := newEnrollmentFixtureExplicit(t, f.inputs)
		sibling.seed(t)
		wantSibling := sibling.enrollFault(t, enrollmenttest.OrdinaryFault{})
		nested := newEnrollmentFixtureExplicit(t, selected.inputs)
		// Nested re-exec deliberately inherits selected's raw environment,
		// so seed it with the same HOME/runtime and a separate project root.
		nested.inputs = selected.inputs.Clone()
		nested.seed(t)
		wantNested := nested.enrollFault(t, enrollmenttest.OrdinaryFault{})
		nestedOutput := filepath.Join(t.TempDir(), "nested.json")
		decoy := filepath.Join(t.TempDir(), "decoy")
		fault := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.ForeignWitness, Path: nestedOutput}
		one := selected.faultChild(t, fault, "enroll-cli", "adhoc", "enroll", "--root", selected.root, "--json", "enroll-scope-replay", nested.root)
		two := sibling.faultChild(t, enrollmenttest.OrdinaryFault{}, "enroll-cli", "adhoc", "enroll", "--root", sibling.root, "--json")
		// Send legacy values deliberately, after the typed encoder has scrubbed them.
		two.Env = append(two.Env, "GO_WEFT_FOREIGN_WITNESS=1", "GO_WEFT_ENROLL_FAULT=finalized",
			"GO_WEFT_ENROLL_BARRIER="+decoy, "GO_WEFT_ENROLL_DSN_TRACE="+decoy)
		var selectedOut, selectedDiag, siblingOut, siblingDiag bytes.Buffer
		one.Stdout, one.Stderr = &selectedOut, &selectedDiag
		two.Stdout, two.Stderr = &siblingOut, &siblingDiag
		if err := one.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = one.Process.Kill(); _ = one.Wait() })
		if err := two.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = two.Process.Kill(); _ = two.Wait() })
		selectedErr := one.Wait()
		enrollmentKind(t, selectedOut.Bytes(), selectedDiag.Bytes(), selectedErr, "adhoc_reference_journal_rollback")
		siblingErr := two.Wait()
		gotSibling := enrollmentResultFromOutput(t, sibling.root, siblingOut.Bytes(), siblingDiag.Bytes(), siblingErr)
		raw, err := os.ReadFile(nestedOutput)
		if err != nil {
			t.Fatal(err)
		}
		gotNested := enrollmentResultFromOutput(t, nested.root, raw, nil, nil)
		if gotSibling != wantSibling || gotNested != wantNested {
			t.Fatalf("fault escaped its direct launch: sibling=%+v nested=%+v", gotSibling, gotNested)
		}
		if !reflect.DeepEqual(parent, f.inputs.Environ()) {
			t.Fatal("fault launch changed parent inputs")
		}
		for _, path := range []string{decoy, decoy + ".ready"} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("unselected ordinary fault wrote %s: %v", path, err)
			}
		}
		// The default driver also ignores even a correctly encoded test wire.
		control := newEnrollmentFixtureExplicit(t)
		control.seed(t)
		want := control.enrollFault(t, enrollmenttest.OrdinaryFault{})
		if got := control.enrollFault(t, enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.ForeignWitness}); got != want {
			t.Fatalf("default driver changed enrollment under the test wire: %+v", got)
		}
	})
}
