package admissionstore

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func testOccurrenceLock(ctx context.Context, s *Store, r Record, fn func() error) error {
	return s.WithOccurrenceEffectLock(ctx, r, fn)
}

func TestOccurrenceOwnerScopeAndStableFile(t *testing.T) {
	s, r := journalFixture(t)
	for _, variant := range []string{"same", "replacement", "key", "scope"} {
		t.Run(variant, func(t *testing.T) {
			other := r
			if variant == "key" || variant == "scope" {
				c := candidate()
				c.SessionRef = ""
				if variant == "key" {
					for i := 0; ; i++ {
						c.Key = fmt.Sprintf("other-key-%d", i)
						if ownerStripeOracle(r.Scope, c.Key) != ownerStripeOracle(r.Scope, r.Key) {
							break
						}
					}
				} else {
					var parts []string
					if err := json.Unmarshal([]byte(r.Scope), &parts); err != nil {
						t.Fatal(err)
					}
					for i := 0; ; i++ {
						c.Scope = fmt.Sprintf("other-scope-%d", i)
						if ownerStripeOracle(scopedAuthority(parts[0], c.Scope, c.Kind), c.Key) != ownerStripeOracle(r.Scope, r.Key) {
							break
						}
					}
				}
				var err error
				other, _, err = s.Resolve(t.Context(), c, func() string { return variant + "-run" })
				if err != nil {
					t.Fatal(err)
				}
			}
			if variant == "replacement" {
				other.Run.RunID, other.SessionRef, other.Digest = "new-run", "new-session", "new-digest"
				other.ObservedRecoveryGeneration++
			}
			err := testOccurrenceLock(t.Context(), s, r, func() error {
				return testOccurrenceLock(t.Context(), New(s.path), other, func() error { return nil })
			})
			if variant == "same" || variant == "replacement" {
				if !errors.Is(err, ErrEffectBusy) {
					t.Fatal("same occurrence admitted a second owner:", err)
				}
			} else if err != nil {
				t.Fatal("independent occurrence serialized:", err)
			}
		})
	}
	path := filepath.Join(filepath.Dir(s.path), fmt.Sprintf("dispatch-lifecycle-%04x.lock", ownerStripeOracle(r.Scope, r.Key)))
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal("missing versioned tuple stripe lock:", err)
	}
	if err = testOccurrenceLock(t.Context(), s, r, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("lock inode was removed/replaced:", err)
	}
}

func uncertainRecoveryFixture(t *testing.T, s *Store, key string) (Record, RecoverySelector, RecoveryView, Effect) {
	t.Helper()
	c := candidate()
	c.Key, c.SessionRef = key, ""
	c.Kind = "redispatch"
	r, _, err := s.Resolve(t.Context(), c, func() string { return key + "-run" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SealUnused(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	e, _, err := s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	sel := RecoverySelector{Scope: r.Scope, Key: r.Key, RunID: r.Run.RunID}
	v, err := s.InspectRecovery(t.Context(), sel, "inspector")
	if err != nil {
		t.Fatal(err)
	}
	return r, sel, v, e
}

func TestRecoveryRevalidatesAfterLookupBeforeLock(t *testing.T) {
	for _, operation := range []string{"begin", "complete"} {
		for _, change := range []string{"replacement", "generation", "audit-only"} {
			t.Run(operation+"/"+change, func(t *testing.T) {
				s := New(filepath.Join(t.TempDir(), "daemon.db"))
				r, sel, v, e := uncertainRecoveryFixture(t, s, "candidate")
				var err error
				if operation == "complete" {
					v, err = s.BeginRecovery(t.Context(), sel, "operator", v.Plan)
					if err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				completed := false
				s.afterRecoveryRead = func() {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				done := make(chan error, 1)
				go func() {
					var err error
					if operation == "begin" {
						_, err = s.BeginRecovery(ctx, sel, "paused", v.Plan)
					} else {
						_, err = s.CompleteRecovery(ctx, sel, "paused", recoveryEvidence(v, e))
					}
					done <- err
				}()
				defer func() {
					unblock()
					if !completed {
						select {
						case <-done:
						case <-ctx.Done():
						}
					}
				}()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("recovery never closed lookup before lock")
				}
				// These real writer transactions must finish while recovery is parked.
				// Thus the lookup holds neither a connection transaction nor the owner.
				other := New(s.path)
				switch change {
				case "generation":
					_, err = other.BeginRecovery(ctx, sel, "new-owner", v.Plan)
				case "audit-only":
					_, err = other.InspectRecovery(ctx, sel, "other-inspector")
				case "replacement":
					current := v
					if operation == "begin" {
						current, err = other.BeginRecovery(ctx, sel, "new-owner", v.Plan)
					}
					if err != nil {
						t.Fatal(err)
					}
					evidence := recoveryEvidence(current, e)
					fact := evidence.Effects["abandon"]
					fact.Result = "applied"
					evidence.Effects["abandon"] = fact
					if _, err = other.CompleteRecovery(ctx, sel, "new-owner", evidence); err != nil {
						t.Fatal(err)
					}
					c := candidate()
					c.Key, c.SessionRef, c.Kind = r.Key, "", "redispatch"
					_, _, err = other.ReplaceRejected(ctx, r, c, func() string { return "replacement-run" })
				}
				if err != nil {
					t.Fatal("interleaved writer could not finish:", err)
				}
				unblock()
				select {
				case err = <-done:
					completed = true
					if change == "audit-only" {
						if err != nil {
							t.Fatal("audit-only inspection changed authority:", err)
						}
					} else if change == "replacement" {
						if !errors.Is(err, ErrNotFound) {
							t.Fatal("recovery retargeted replaced run:", err)
						}
					} else if !errors.Is(err, ErrConflict) {
						t.Fatal("recovery accepted changed captured generation:", err)
					}
				case <-ctx.Done():
					t.Fatal("recovery did not finish after lookup barrier")
				}
			})
		}
	}
}

func recoveryEvidence(v RecoveryView, e Effect) RecoveryEvidence {
	return RecoveryEvidence{Version: 1, RecoveryID: v.Submission.RecoveryID, Generation: v.Submission.Generation, Plan: v.Plan, Reason: "confirmed no effect", Reference: "provider inspection", ClientsStopped: true, RequestsDrained: true, Effects: map[string]RecoveryFact{"abandon": {ID: e.ID, Digest: e.Digest, Result: "not_applied"}}}
}

func TestRecoveryOccurrenceOwnerExclusion(t *testing.T) {
	for _, operation := range []string{"begin", "complete"} {
		for _, same := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/same=%t", operation, same), func(t *testing.T) {
				s := New(filepath.Join(t.TempDir(), "daemon.db"))
				r, sel, v, e := uncertainRecoveryFixture(t, s, "b")
				a := r
				if !same {
					a, _, _, _ = uncertainRecoveryFixture(t, s, ownerStripeKey(t, r, false))
				}
				if operation == "complete" {
					var err error
					v, err = s.BeginRecovery(t.Context(), sel, "operator", v.Plan)
					if err != nil {
						t.Fatal(err)
					}
				}
				err := testOccurrenceLock(t.Context(), New(s.path), a, func() error {
					var err error
					if operation == "begin" {
						_, err = s.BeginRecovery(t.Context(), sel, "operator", v.Plan)
					} else {
						_, err = s.CompleteRecovery(t.Context(), sel, "operator", recoveryEvidence(v, e))
					}
					return err
				})
				if same {
					if !errors.Is(err, ErrEffectBusy) {
						t.Fatal("recovery bypassed live same-occurrence owner:", err)
					}
					after, err := s.ReadSubmission(t.Context(), r)
					if err != nil || after.Generation != v.Submission.Generation || after.RecoveryID != v.Submission.RecoveryID {
						t.Fatal("refused recovery changed authority:", err)
					}
				} else if err != nil {
					t.Fatal("independent recovery blocked:", err)
				}
			})
		}
	}
}

func ownerStripeOracle(scope, key string) uint64 {
	raw, _ := json.Marshal([]string{"dispatch-lifecycle:v1", scope, key})
	sum := sha256.Sum256(raw)
	return binary.BigEndian.Uint64(sum[:8]) % LifecycleLockStripes
}

func ownerStripeKey(t *testing.T, r Record, same bool) string {
	t.Helper()
	for i := 0; i < 1000000; i++ {
		key := fmt.Sprintf("stripe-%d", i)
		if key != r.Key && (ownerStripeOracle(r.Scope, key) == ownerStripeOracle(r.Scope, r.Key)) == same {
			return key
		}
	}
	t.Fatal("no stripe key found")
	return ""
}

func TestRecoveryStripeOwnerExclusion(t *testing.T) {
	for _, operation := range []string{"begin", "complete"} {
		for _, same := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/same-stripe=%t", operation, same), func(t *testing.T) {
				s := New(filepath.Join(t.TempDir(), "daemon.db"))
				r, sel, v, e := uncertainRecoveryFixture(t, s, "recover")
				holder, _, _, _ := uncertainRecoveryFixture(t, s, ownerStripeKey(t, r, same))
				if operation == "complete" {
					var err error
					v, err = s.BeginRecovery(t.Context(), sel, "operator", v.Plan)
					if err != nil {
						t.Fatal(err)
					}
				}
				recover := func() error {
					var err error
					if operation == "begin" {
						_, err = s.BeginRecovery(t.Context(), sel, "operator", v.Plan)
					} else {
						_, err = s.CompleteRecovery(t.Context(), sel, "operator", recoveryEvidence(v, e))
					}
					return err
				}
				err := testOccurrenceLock(t.Context(), New(s.path), holder, recover)
				if same {
					if !errors.Is(err, ErrEffectBusy) {
						t.Fatal("recovery bypassed held same stripe:", err)
					}
					after, err := s.ReadSubmission(t.Context(), r)
					if err != nil || after.Generation != v.Submission.Generation || after.RecoveryID != v.Submission.RecoveryID {
						t.Fatal("stripe refusal changed recovery authority:", err)
					}
					if err := recover(); err != nil {
						t.Fatal("recovery after stripe release:", err)
					}
				} else if err != nil {
					t.Fatal("different-stripe recovery blocked:", err)
				}
			})
		}
	}
}

func TestLifecycleStripeEncoding(t *testing.T) {
	// Fixed vectors make scope/run/key mutations deterministic, independent of the
	// random authority ID used by database fixtures and chance stripe collisions.
	for i := 0; i < 32; i++ {
		r := Record{Scope: fmt.Sprintf("authority/op-%d", i), Key: fmt.Sprintf("key-%d", i)}
		r.Run.RunID = "candidate-run"
		got, err := occurrenceStripe(r)
		if err != nil || got != ownerStripeOracle(r.Scope, r.Key) {
			t.Fatalf("stripe tuple encoding changed: got=%d err=%v", got, err)
		}
	}
}

func TestLifecycleStripeFilesBounded(t *testing.T) {
	s, r := journalFixture(t)
	for i := 0; i < 2*LifecycleLockStripes; i++ {
		r.Key = fmt.Sprintf("file-bound-%d", i)
		if err := s.WithOccurrenceEffectLock(t.Context(), r, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(s.path), "dispatch-lifecycle-*.lock"))
	if err != nil || len(files) > LifecycleLockStripes || len(files) == 0 {
		t.Fatalf("stripe file count=%d err=%v", len(files), err)
	}
	for _, path := range files {
		var stripe uint64
		if n, err := fmt.Sscanf(filepath.Base(path), "dispatch-lifecycle-%04x.lock", &stripe); err != nil || n != 1 || stripe >= LifecycleLockStripes {
			t.Fatalf("invalid stripe file %s: %v", path, err)
		}
	}
}
