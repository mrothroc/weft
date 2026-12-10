//go:build unix

package adhoclease_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestContinuityLockDeadlinePublishesUnresolved(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	release, err := adhoclease.HoldContinuityForTest(t.Context(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	unlock := func() { once.Do(release) }
	t.Cleanup(unlock)
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	before := continuityExpiry(t, f, g)
	effects, err := recordContinuityProbe(ctx, f, g)
	if !errors.Is(err, context.DeadlineExceeded) || effects != 0 {
		t.Fatalf("held-lock deadline did not deny recorder: err=%v effects=%d", err, effects)
	}
	assertContinuityState(t, f, "unresolved")
	assertNoContinuityExtension(t, f, g, before)
	unlock()
	f.clock.Add(int64(100 * time.Millisecond))
	if _, err := f.store.Renew(t.Context(), g); err != nil {
		t.Errorf("lock deadline poisoned healthy renewal: %v", err)
	}
	assertContinuityState(t, f, "validated")
}

func TestContinuityIssuerAcquisitionPublishesFailure(t *testing.T) {
	for _, caller := range []string{"lookup", "rotation"} {
		t.Run(caller, func(t *testing.T) {
			for _, failure := range []string{"deadline", "canceled", "replaced_anchor", "malformed_anchor"} {
				t.Run(failure, func(t *testing.T) {
					f := newFixture(t)
					g := f.grant(t)
					retainContinuityDivergence(t, f, g)
					before := continuityExpiry(t, f, g)
					ctx := t.Context()
					var restore func()
					if failure == "deadline" || failure == "canceled" {
						release, err := adhoclease.HoldContinuityForTest(t.Context(), f.store)
						if err != nil {
							t.Fatal(err)
						}
						var once sync.Once
						restore = func() { once.Do(release) }
						t.Cleanup(restore)
						var fire func() error
						ctx, fire = continuityFailureContext(t, failure)
						if err := fire(); err == nil || !errors.Is(err, ctx.Err()) {
							t.Fatalf("injected cancellation=%v, context=%v", err, ctx.Err())
						}
					} else {
						anchor := filepath.Join(f.config.IssuerDirectory, "continuity.lock.anchor")
						if failure == "replaced_anchor" {
							if err := os.Rename(anchor, anchor+".saved"); err != nil {
								t.Fatal(err)
							}
							if err := os.WriteFile(anchor, nil, 0600); err != nil {
								t.Fatal(err)
							}
							restore = func() {
								if err := os.Remove(anchor); err != nil {
									t.Error(err)
								}
								if err := os.Rename(anchor+".saved", anchor); err != nil {
									t.Error(err)
								}
							}
						} else {
							if err := os.Chmod(anchor, 0644); err != nil {
								t.Fatal(err)
							}
							restore = func() {
								if err := os.Chmod(anchor, 0600); err != nil {
									t.Error(err)
								}
							}
						}
					}
					fix := restore
					var restoreOnce sync.Once
					restore = func() { restoreOnce.Do(fix) }
					t.Cleanup(restore)
					var err error
					if caller == "lookup" {
						keys, lookupErr := f.store.ReferenceKeys(ctx, "provider")
						err = lookupErr
						if len(keys) != 0 {
							t.Error("failed acquisition returned keys")
						}
					} else {
						err = f.store.RotateReferenceIssuer(ctx)
					}
					restore() // Repair only the obstruction, never continuity divergence.
					if err == nil {
						t.Fatal("acquisition positive control did not fail")
					}
					if failure == "deadline" || failure == "canceled" {
						assertContinuityState(t, f, "unresolved")
						if !errors.Is(err, ctx.Err()) {
							t.Errorf("lost acquisition context cause: %v", err)
						}
					} else {
						assertContinuityState(t, f, "quarantined")
					}
					assertNoContinuityExtension(t, f, g, before)
					f.clock.Add(int64(100 * time.Millisecond))
					_, err = f.store.Renew(t.Context(), g)
					assertContinuityHardRenewal(t, err)
					assertContinuityState(t, f, "quarantined")
					assertNoContinuityExtension(t, f, g, before)
				})
			}
		})
	}
}

func TestContinuityRotationPolicyDoesNotPoisonRenewal(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	if err := f.store.RotateReferenceIssuer(t.Context()); err == nil {
		t.Fatal("active grant unexpectedly allowed rotation")
	}
	assertContinuityState(t, f, "validated")
	f.clock.Add(int64(100 * time.Millisecond))
	if _, err := f.store.Renew(t.Context(), g); err != nil {
		t.Errorf("ordinary rotation refusal poisoned authority: %v", err)
	}
}

func TestContinuityRevalidationRetainsNativeLockThroughUpdate(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	other, err := adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	})
	adhoclease.SetContinuityUnresolvedForTest(f.store)
	beforeUpdate, releaseUpdate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseUpdate) }) }
	t.Cleanup(release)
	installContinuityRenewalProbe(t, f, func(context.Context, string) { close(beforeUpdate); <-releaseUpdate })
	defer release()
	f.clock.Add(int64(100 * time.Millisecond))
	done := make(chan error, 1)
	var completed atomic.Bool
	go func() { _, err := f.store.Renew(t.Context(), g); completed.Store(true); done <- err }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-beforeUpdate:
	case <-ctx.Done():
		t.Fatal("renewal did not reach UPDATE barrier")
	}
	entered := false
	write := func(conn *sql.Conn) error {
		entered = true
		if !completed.Load() {
			t.Error("independent writer entered before renewal completed")
		}
		_, err := conn.ExecContext(t.Context(), "UPDATE adhoc_grants SET expires_at=expires_at WHERE lease_token=?", g.Run.Lease.Token)
		return err
	}
	// Real first-flock result, not a timeout-based assertion that B is blocked.
	acquired, probeErr := adhoclease.TryContinuityWriteForTest(ctx, other, write)
	if probeErr != nil {
		t.Errorf("native writer probe failed: %v", probeErr)
	}
	if acquired || entered {
		t.Error("revalidation released native continuity lock before expiry UPDATE")
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("renewal failed: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("renewal did not join")
	}
	entered = false
	if err := adhoclease.WriteContinuityForTest(ctx, other, write); err != nil {
		t.Fatal(err)
	}
	if !entered {
		t.Error("positive control: writer never entered after renewal")
	}
}

type gateProcessState struct {
	Path, Runtime, Done, IssuerDirectory string
	Grant                                adhoclease.Grant
}

func TestEffectGateProcessHelper(t *testing.T) {
	path := os.Getenv("WEFT_ADHOC_GATE_TEST")
	if path == "" {
		t.Skip("subprocess entry only")
	}
	relative, err := filepath.Rel(os.TempDir(), path)
	if err != nil {
		t.Fatal(err)
	}
	confined, err := os.OpenRoot(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := confined.Close(); err != nil {
			t.Error(err)
		}
	}()
	file, err := confined.Open(relative)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(file)
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	var state gateProcessState
	if err = json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(state.Runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	authorityConfig := adhoclease.Config{Path: state.Path, Layout: layout, IssuerDirectory: state.IssuerDirectory}
	store, err := adhoclease.Open(t.Context(), authorityConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err = store.Fence(t.Context(), state.Grant); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(state.Done, []byte("fenced"), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestEffectGateSerializesIndependentProcessFence(t *testing.T) {
	f := newFixture(t)
	f.request.TTL = time.Minute
	g := f.grant(t)
	op := operation(t, "progress")
	if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	callbackDone := make(chan error, 1)
	effectPath := filepath.Join(t.TempDir(), "effect-commit")
	go func() {
		callbackDone <- f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { close(entered); <-release; return os.WriteFile(effectPath, []byte("committed"), 0600) })
	}()
	<-entered
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	donePath := filepath.Join(t.TempDir(), "fenced")
	statePath := filepath.Join(t.TempDir(), "state.json")
	raw, err := json.Marshal(gateProcessState{Path: f.config.Path, Runtime: f.config.Layout.Root, Done: donePath, IssuerDirectory: f.config.IssuerDirectory, Grant: g})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(statePath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestEffectGateProcessHelper$")
	cmd.Env = append(os.Environ(), "WEFT_ADHOC_GATE_TEST="+statePath)
	childDone := make(chan error, 1)
	go func() {
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("owned helper: %s", output)
		}
		childDone <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var state string
		if err = f.db.QueryRow("SELECT state FROM adhoc_grants WHERE lease_token=?", g.Run.Lease.Token).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if _, doneErr := os.Stat(donePath); doneErr == nil {
			break
		}
		if state == "revoking" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper did not request revocation")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err = os.Stat(donePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("hard fence passed an admitted effect:", err)
	}
	// Renewal bypasses the native gate; now that revoking is visible it refuses,
	// rather than hanging behind the admitted callback.
	start := time.Now()
	if _, err = f.store.Renew(t.Context(), g); err == nil {
		t.Fatal("revoking grant renewed")
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatal("renewal waited on effect gate")
	}
	close(release)
	released = true
	if err = <-callbackDone; err != nil {
		t.Fatal(err)
	}
	if err = <-childDone; err != nil {
		t.Fatal(err)
	}
	if err = f.store.Confirm(t.Context(), g, op, f.store.Receipt(g, op)); err != nil {
		t.Fatal("admitted effect receipt lost:", err)
	}
	if err = f.store.RecordIntent(t.Context(), g, operation(t, "progress"), adhoclease.Active); err == nil {
		t.Fatal("new effect passed hard fence")
	}
}
