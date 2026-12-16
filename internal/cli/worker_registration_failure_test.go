package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/workerscope"
)

func registrationStoredCredential(id, access string) workercred.Credential {
	c := workercred.Credential{WorkerID: id, AccessToken: access, RefreshToken: "fixture-refresh", AccessTokenExpiry: time.Now().Add(time.Hour)}
	c.SetScope("test-scope")
	return c
}
func registrationDirectorySnapshot(t *testing.T, path string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(path, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		snapshot[entry.Name()] = string(raw)
	}
	return snapshot
}

func TestWorkerRegister_PublicationFailures(t *testing.T) {
	points := []string{"marker-temp-created", "marker-temp-written", "marker-temp-synced", "marker-renamed", "marker-synced", "pin-temp-created", "pin-temp-written", "pin-temp-synced", "pin-renamed", "pin-synced", "source-created", "credential-saved", "pin-finalized", "pointer-written", "pointer-verified", "marker-cleared", "marker-clear-synced", "before-report", "save-unknown", "pointer-error", "final-pin-error"}
	for _, point := range points {
		t.Run(point, func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.writePin(f.a)
			old := registrationStoredCredential(f.id, "old-access")
			if err := workercred.NewFileCredentialSource(f.id).Save(old); err != nil {
				t.Fatal(err)
			}
			if _, err := workercred.WriteDefaultWorkerID(f.id); err != nil {
				t.Fatal(err)
			}
			originalCheckpoint := workerRegistrationCheckpoint
			t.Cleanup(func() { workerRegistrationCheckpoint = originalCheckpoint })
			fired := false
			workerRegistrationCheckpoint = func(stage string) error {
				if stage == point {
					fired = true
					return fmt.Errorf("injected publication interruption")
				}
				if point == "pointer-error" && stage == "credential-saved" {
					home, _ := os.UserHomeDir()
					path := filepath.Join(home, ".weft", "workers", workercred.DefaultPointerFileName)
					if err := os.Remove(path); err != nil {
						return err
					}
					if err := os.Mkdir(path, 0700); err != nil {
						return err
					}
					fired = true
				}
				if point == "final-pin-error" && stage == "credential-saved" {
					f.writePin(f.a)
					fired = true
				}
				return nil
			}
			f.save = func(c workercred.Credential) error {
				if _, err := os.Stat(f.pin + workerRegistrationPendingExt); err != nil {
					t.Fatalf("registration marker cleared before credential and pointer finalisation: %v", err)
				}
				if point == "save-unknown" {
					fired = true
					return errors.New("unknown save result")
				}
				return workercred.NewFileCredentialSource(c.WorkerID).Save(c)
			}
			out, err := f.run(true)
			if err == nil || !fired {
				t.Fatalf("fault was not reached: %s error=%v", point, err)
			}
			if strings.Contains(out, "Saved worker credential") || strings.Contains(out, "Rebound worker") {
				t.Fatalf("failure reported success: %s", out)
			}
			marker := f.pin + workerRegistrationPendingExt
			_, statErr := os.Stat(marker)
			published := point != "marker-temp-created" && point != "marker-temp-written" && point != "marker-temp-synced"
			cleared := point == "marker-cleared" || point == "marker-clear-synced" || point == "before-report"
			if published && !cleared {
				if statErr != nil {
					t.Fatalf("failure removed pending marker: %v", statErr)
				}
				for _, root := range []string{f.a, f.b} {
					_, pending, startErr := selectEffectiveWorkerCredentialBeforeSpawn(root)
					if point == "pointer-error" {
						if startErr == nil {
							t.Fatal("unreadable pointer admitted startup")
						}
					} else {
						assertIncompleteRegistration(t, startErr, "partial registration admitted startup")
					}
					if pending != nil {
						t.Fatal("partial registration reached derive")
					}
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("unexpected marker state: %v", statErr)
			}
			workerRegistrationCheckpoint = originalCheckpoint
			if point == "pointer-error" {
				home, _ := os.UserHomeDir()
				if err := os.Remove(filepath.Join(home, ".weft", "workers", workercred.DefaultPointerFileName)); err != nil {
					t.Fatal(err)
				}
			}
			f.save = func(c workercred.Credential) error { return workercred.NewFileCredentialSource(c.WorkerID).Save(c) }
			if _, err := f.run(true); err != nil {
				t.Fatalf("same-target convergence: %v", err)
			}
			if err := checkWorkerRegistrationPending(f.id); err != nil {
				t.Fatal(err)
			}
			selected, pending, startErr := selectEffectiveWorkerCredentialBeforeSpawn(f.b)
			if startErr != nil || pending != nil || selected.credential.AccessToken != "new-access" {
				t.Fatalf("recovered identity: %s pending=%v error=%v", selected.credential.WorkerID, pending != nil, startErr)
			}
		})
	}
}

func TestWorkerRegister_PendingRecordValidation(t *testing.T) {
	for _, kind := range []string{"truncated", "unknown", "duplicate", "missing", "oversized", "version", "operation", "identity", "root", "scope", "trailing", "permissions", "symlink", "different-target", "different-scope", "no-opt-in"} {
		t.Run(kind, func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.writePin(f.a)
			f.pending(f.b)
			path := f.pin + workerRegistrationPendingExt
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var record map[string]any
			if err = json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			flag := true
			switch kind {
			case "truncated":
				raw = []byte("{")
			case "unknown":
				record["unknown"] = true
			case "duplicate":
				raw = bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1)
			case "missing":
				delete(record, "previous_root")
			case "oversized":
				raw = bytes.Repeat([]byte(" "), workerRegistrationRecordLimit+1)
			case "version":
				record["version"] = 2
			case "operation":
				record["operation_id"] = "invalid"
			case "identity":
				record["worker_id"] = "other-worker"
			case "root":
				record["target_root"] = "relative"
			case "scope":
				record["scope_id"] = ""
			case "trailing":
				raw = append(raw, []byte(" {}")...)
			case "different-target":
				record["target_root"] = f.a
			case "different-scope":
				record["scope_id"] = "other-scope"
			case "no-opt-in":
				flag = false
			}
			switch kind {
			case "unknown", "missing", "version", "operation", "identity", "root", "scope", "different-target", "different-scope":
				raw, err = json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err = writeRegistrationFixtureFile(path, raw); err != nil {
				t.Fatal(err)
			}
			if kind == "permissions" {
				if err = os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "symlink" {
				target := filepath.Join(t.TempDir(), "marker")
				if err = os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			before := registrationDirectorySnapshot(t, filepath.Dir(path))
			_, err = f.run(flag)
			assertIncompleteRegistration(t, err, "invalid pending record did not refuse")
			after := registrationDirectorySnapshot(t, filepath.Dir(path))
			if fmt.Sprint(before) != fmt.Sprint(after) || len(f.calls) != 0 {
				t.Fatalf("pending refusal wrote state: %v", f.calls)
			}
			assertIncompleteRegistration(t, checkWorkerRegistrationPending(f.id), "pending guard failed closed")
			assertIncompleteRegistration(t, runWorkerRefresh(&cobra.Command{}, f.id), "refresh ignored unsafe pending intent")
			assertIncompleteRegistration(t, runWorkerRevoke(&cobra.Command{}, f.id), "revoke ignored unsafe pending intent")
			if len(f.calls) != 0 {
				t.Fatalf("lifecycle refusal touched source: %v", f.calls)
			}

		})
	}
}

func TestWorkerRegister_DirectoryLockAndMarkerOwnership(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.a)
	first, err := beginWorkerRegistration(f.id, f.b, "test-scope", true)
	if err != nil {
		t.Fatal(err)
	}
	defer first.close()
	original, err := os.ReadFile(first.markerPath)
	if err != nil {
		t.Fatal(err)
	}
	second, err := beginWorkerRegistration(f.id, f.b, "test-scope", true)
	if second != nil {
		second.close()
		t.Fatal("concurrent writer acquired registration ownership")
	}
	assertIncompleteRegistration(t, err, "live registration owner was ignored")
	after, _ := os.ReadFile(first.markerPath)
	if !bytes.Equal(original, after) {
		t.Fatal("contending writer replaced marker")
	}
	first.close()
	retry, err := beginWorkerRegistration(f.id, f.b, "test-scope", true)
	if err != nil {
		t.Fatal(err)
	}
	defer retry.close()
	if retry.intent.OperationID != first.intent.OperationID {
		t.Fatal("retry replaced recorded operation")
	}
}

func TestWorkerRegistrationCrashChild(t *testing.T) {
	point := os.Getenv("GO_WORKER_REGISTRATION_CRASH_POINT")
	if point == "" {
		return
	}
	root := os.Getenv("GO_WORKER_REGISTRATION_ROOT")
	pin := os.Getenv("GO_WORKER_REGISTRATION_PIN")
	id, err := defaultCLIWorkerID()
	if err != nil {
		t.Fatal(err)
	}
	workerPinPathFn = func(string) (string, error) { return pin, nil }
	t.Chdir(root)
	capacityTestIdentity(t, root, id)
	stubWorkerOperators(t, workerOperatorStubs{
		register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) { return id, nil },
		mint: func(context.Context, string, string) (workercred.Credential, error) {
			return registrationStoredCredential(id, "new-access"), nil
		},
	})
	workerRegistrationCheckpoint = func(stage string) error {
		if stage == point {
			ready := filepath.Join(root, "registration-ready")
			if err := writeRegistrationFixtureFile(ready+".tmp", []byte(id)); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(ready+".tmp", ready); err != nil { // #nosec G703 -- root is the parent test's t.TempDir, passed to this same-binary child.
				t.Fatal(err)
			}
			for {
				time.Sleep(time.Hour)
			}
		}
		return nil
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.Flags().Bool("rebind-project-root", true, "")
	cmd.Flags().String("config", "", "")
	bindProcessProject(t)
	if err := runWorkerRegister(cmd, "test-scope"); err != nil {
		t.Fatal(err)
	}
	t.Fatal("crash checkpoint was not reached")
}

func TestWorkerRegister_ProcessCrashRetry(t *testing.T) {
	for _, point := range []string{"marker-synced", "pin-synced", "credential-saved", "pointer-verified"} {
		t.Run(point, func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.writePin(f.a)
			if err := workercred.NewFileCredentialSource(f.id).Save(registrationStoredCredential(f.id, "old-access")); err != nil {
				t.Fatal(err)
			}
			if _, err := workercred.WriteDefaultWorkerID(f.id); err != nil {
				t.Fatal(err)
			}
			ready := filepath.Join(f.b, "registration-ready")
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			child := exec.Command(self, "-test.run=^TestWorkerRegistrationCrashChild$")
			child.Env = runtimeenv.WorkerEnv(append(os.Environ(), "GO_WORKER_REGISTRATION_CRASH_POINT="+point, "GO_WORKER_REGISTRATION_ROOT="+f.b, "GO_WORKER_REGISTRATION_PIN="+f.pin))
			var output bytes.Buffer
			child.Stdout = &output
			child.Stderr = &output
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			waited := false
			defer func() {
				if !waited {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			}()
			deadline := time.Now().Add(30 * time.Second)
			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				if time.Now().After(deadline) {
					_ = child.Process.Kill()
					_ = child.Wait()
					waited = true
					t.Fatalf("crash child did not reach %s: %s", point, output.String())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := child.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = child.Wait()
			waited = true
			scope := os.Getenv(workerscope.ScopeEnv)
			if !workerscope.ValidScope(scope) {
				t.Fatalf("invalid TestMain worker scope %q", scope)
			}
			want := "weft-test-worker-" + scope
			observed, err := os.ReadFile(ready) // #nosec G703 -- parent test resolves the marker in its private fixture project.
			if err != nil || string(observed) != want || f.id != want {
				t.Fatalf("crash child ID = %q, retry ID = %q, error = %v, want %q", observed, f.id, err, want)
			}
			assertIncompleteRegistration(t, checkWorkerRegistrationPending(f.id), "process crash removed registration guard")
			for _, root := range []string{f.a, f.b} {
				_, pending, startErr := selectEffectiveWorkerCredentialBeforeSpawn(root)
				assertIncompleteRegistration(t, startErr, "process crash admitted startup")
				if pending != nil {
					t.Fatal("process crash reached derive")
				}
			}
			f.save = func(c workercred.Credential) error { return workercred.NewFileCredentialSource(c.WorkerID).Save(c) }
			if _, err := f.run(true); err != nil {
				t.Fatalf("killed writer did not release lock for retry: %v", err)
			}
			if err := checkWorkerRegistrationPending(f.id); err != nil {
				t.Fatal(err)
			}
			selected, pending, startErr := selectEffectiveWorkerCredentialBeforeSpawn(f.b)
			if startErr != nil || pending != nil || selected.credential.WorkerID != f.id || selected.credential.AccessToken != "new-access" {
				t.Fatalf("recovered identity: %s pending=%v error=%v", selected.credential.WorkerID, pending != nil, startErr)
			}
		})
	}
}

func TestWorkerRegistration_RejectsUnsafeIdentityBeforePath(t *testing.T) {
	f := newRegistrationFixture(t)
	original := workerPinPathFn
	called := false
	workerPinPathFn = func(string) (string, error) { called = true; return f.pin, nil }
	t.Cleanup(func() { workerPinPathFn = original })
	for _, id := range []string{"../worker", ".", "..", "bad\nworker", "bad\\worker"} {
		called = false
		if err := checkWorkerRegistrationPending(id); err == nil || called {
			t.Fatalf("unsafe identity reached pin path: id=%q error=%v called=%v", id, err, called)
		}
	}
}

func TestWorkerRegister_MatchingPinRemainsUntouched(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.b)
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(f.pin, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	f.save = func(workercred.Credential) error {
		info, err := os.Stat(f.pin)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(stamp) {
			t.Fatal("matching registration rewrote its unchanged root pin")
		}
		return nil
	}
	if _, err := f.run(false); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerRegister_ProviderIdentityAndScopeValidated(t *testing.T) {
	for _, kind := range []string{"returned-pin", "returned-invalid", "minted-id", "minted-scope"} {
		t.Run(kind, func(t *testing.T) {
			f := newRegistrationFixture(t)
			switch kind {
			case "returned-pin":
				id := "provider-worker"
				path, _ := workerPinPathFn(id)
				if err := os.WriteFile(path, []byte(f.a+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				operatorRegisterWorker = func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
					f.calls = append(f.calls, "register")
					return id, nil
				}
			case "returned-invalid":
				operatorRegisterWorker = func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
					f.calls = append(f.calls, "register")
					return "../worker", nil
				}
			case "minted-id", "minted-scope":
				operatorMintCredential = func(context.Context, string, string) (workercred.Credential, error) {
					f.calls = append(f.calls, "mint")
					c := registrationStoredCredential(f.id, "new-access")
					if kind == "minted-id" {
						c.WorkerID = "different-worker"
					} else {
						c.SetScope("different-scope")
					}
					return c, nil
				}
			}
			before := registrationDirectorySnapshot(t, filepath.Dir(f.pin))
			_, err := f.run(false)
			if err == nil {
				t.Fatal("provider identity or scope substitution was accepted")
			}
			if kind == "returned-pin" && (!strings.Contains(err.Error(), f.a) || !strings.Contains(err.Error(), f.b)) {
				t.Fatalf("mapped identity refusal omitted roots: %v", err)
			}
			for _, call := range f.calls {
				if call == "source" || call == "save" {
					t.Fatalf("identity refusal touched credential source: %v", f.calls)
				}
			}
			if fmt.Sprint(before) != fmt.Sprint(registrationDirectorySnapshot(t, filepath.Dir(f.pin))) {
				t.Fatal("identity refusal changed pin/marker files")
			}
		})
	}
}

func TestWorkerRegister_RootResolutionMatchesStartup(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.b)
	nested := filepath.Join(f.b, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	if _, err := f.run(false); err != nil {
		t.Fatalf("nested cwd did not retain project root: %v", err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(f.b, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(alias)
	resolved := projectRoot()
	startErr := pinWorkerProjectRoot(f.id, resolved)
	_, registrationErr := f.run(false)
	if (startErr == nil) != (registrationErr == nil) {
		t.Fatalf("startup and registration disagree for cwd alias: startup=%v register=%v", startErr, registrationErr)
	}
	f.writePin(f.b + string(filepath.Separator) + ".")
	_, err := f.run(false)
	if err == nil {
		t.Fatal("registration silently canonicalised a lexically different legacy pin")
	}
}

func TestWorkerRegister_UnreadablePinRefusesBeforeWrites(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.b)
	original := workerRegistrationCheckpoint
	t.Cleanup(func() { workerRegistrationCheckpoint = original })
	readAttempt := false
	workerRegistrationCheckpoint = func(stage string) error {
		if stage == "pin-read" {
			readAttempt = true
			return os.ErrPermission
		}
		return nil
	}
	_, err := f.run(true)
	if !readAttempt || err == nil || len(f.calls) != 0 {
		t.Fatalf("unreadable pin was not refused before writes: attempted=%v error=%v calls=%v", readAttempt, err, f.calls)
	}
}

func TestWorkerRegister_PartialPointerRetryConverges(t *testing.T) {
	for _, mapped := range []bool{false, true} {
		t.Run(fmt.Sprint(mapped), func(t *testing.T) {
			f := newRegistrationFixture(t)
			if mapped {
				f.id = "provider-worker"
				f.pin, _ = workerPinPathFn(f.id)
			}
			f.writePin(f.a)
			if _, err := workercred.WriteDefaultWorkerID(f.id); err != nil {
				t.Fatal(err)
			}
			f.save = func(c workercred.Credential) error { return workercred.NewFileCredentialSource(c.WorkerID).Save(c) }
			original := workerRegistrationCheckpoint
			t.Cleanup(func() { workerRegistrationCheckpoint = original })
			workerRegistrationCheckpoint = func(stage string) error {
				if stage == "pointer-written" {
					home, _ := os.UserHomeDir()
					path := filepath.Join(home, ".weft", "workers", workercred.DefaultPointerFileName)
					if err := os.WriteFile(path, []byte("../torn-pointer"), 0600); err != nil {
						return err
					}
					return errors.New("interrupted pointer write")
				}
				return nil
			}
			_, err := f.run(true)
			assertIncompleteRegistration(t, err, "torn pointer lost pending intent")
			workerRegistrationCheckpoint = original
			if _, err := f.run(true); err != nil {
				t.Fatalf("explicit pending retry could not repair torn discovery pointer: %v", err)
			}
			if err := checkWorkerRegistrationPending(f.id); err != nil {
				t.Fatal(err)
			}
			id, err := workercred.ReadDefaultWorkerID()
			if err != nil || id != f.id {
				t.Fatalf("recovered pointer=%q error=%v", id, err)
			}
		})
	}
}

// writeRegistrationFixtureFile confines fixture writes to their opened parent,
// matching the root-based helpers used by other CLI process tests.
func writeRegistrationFixtureFile(path string, data []byte) (err error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return root.WriteFile(filepath.Base(path), data, 0600)
}
