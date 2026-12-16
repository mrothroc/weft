package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/workerscope"
)

func TestWorkerIDsUseTestScope(t *testing.T) {
	const scope = "1234567890abcdef1234567890abcdef"
	t.Setenv(workerscope.ScopeEnv, scope)
	got, err := defaultCLIWorkerID()
	if err != nil || got != "weft-test-worker-"+scope {
		t.Fatalf("stable worker id = %q, %v", got, err)
	}
	local, err := workerID()
	if err != nil || !strings.HasPrefix(local, "worker-test-"+scope+"-") {
		t.Fatalf("local worker id = %q, %v", local, err)
	}
	t.Setenv(workerscope.ScopeEnv, "invalid")
	if id, err := defaultCLIWorkerID(); err == nil || id != "" {
		t.Fatalf("invalid scope yielded worker id %q, %v", id, err)
	}
}

func TestWorkerCommandsRefuseProductionIDs(t *testing.T) {
	for _, run := range []func(*cobra.Command, string) error{runWorkerRefresh, runWorkerRevoke} {
		if err := run(&cobra.Command{}, "weft-worker-operator"); err == nil ||
			!strings.Contains(err.Error(), "worker_test_production_identity") {
			t.Fatalf("expected production identity refusal, got %v", err)
		}
	}
}

type registrationFixture struct {
	t             *testing.T
	a, b, id, pin string
	calls         []string
	saved         workercred.Credential
	save          func(workercred.Credential) error
}

func newRegistrationFixture(t *testing.T) *registrationFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	t.Setenv("WEFT_WORKER_STDOUT", "off")
	id, err := defaultCLIWorkerID()
	if err != nil {
		t.Fatal(err)
	}
	f := &registrationFixture{t: t, id: id}
	for _, dst := range []*string{&f.a, &f.b} {
		*dst = capacityProject(t, capacityYAML)
		cliartifact.InitGitRepoForCLI(t, *dst)
		cliWorkspaceGit(t, *dst, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "initial")
		physical, err := filepath.EvalSymlinks(*dst)
		if err != nil {
			t.Fatal(err)
		}
		*dst = physical
	}
	t.Chdir(f.b)
	capacityTestIdentity(t, f.b, f.id)
	dir := withTempPinDir(t)
	f.pin = filepath.Join(dir, f.id+workerProjectRootPinExt)
	old := newWorkerCredentialSource
	t.Cleanup(func() { newWorkerCredentialSource = old })
	newWorkerCredentialSource = func(id string) workercred.Source {
		f.calls = append(f.calls, "source")
		return &registrationTestSource{f: f}
	}
	stubWorkerOperators(t, workerOperatorStubs{
		register: func(_ context.Context, identity coreworker.WorkerIdentity, _ string) (string, error) {
			f.calls = append(f.calls, "register")
			if identity.Labels[coreworker.ProjectRootLabel] != f.b {
				t.Fatalf("registration root = %q", identity.Labels[coreworker.ProjectRootLabel])
			}
			return f.id, nil
		},
		mint: func(_ context.Context, id, scope string) (workercred.Credential, error) {
			f.calls = append(f.calls, "mint")
			c := workercred.Credential{WorkerID: id, AccessToken: "new-access", RefreshToken: "new-refresh", AccessTokenExpiry: time.Now().Add(time.Hour)}
			c.SetScope(scope)
			return c, nil
		},
	})
	return f
}

type registrationTestSource struct{ f *registrationFixture }

func (s *registrationTestSource) Load() (workercred.Credential, error) { return s.f.saved, nil }
func (s *registrationTestSource) Delete() error                        { s.f.calls = append(s.f.calls, "delete"); return nil }
func (s *registrationTestSource) Save(c workercred.Credential) error {
	s.f.calls = append(s.f.calls, "save")
	if s.f.save != nil {
		if err := s.f.save(c); err != nil {
			return err
		}
	}
	s.f.saved = c
	return nil
}
func (f *registrationFixture) run(rebind bool) (string, error) {
	f.t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.Flags().Bool("rebind-project-root", rebind, "")
	cmd.Flags().String("config", "", "")
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	defer bindFixtureProject()()
	err := runWorkerRegister(cmd, "test-scope")
	return out.String(), err
}
func (f *registrationFixture) writePin(root string) {
	f.t.Helper()
	if err := os.WriteFile(f.pin, []byte(root+"\n"), 0600); err != nil {
		f.t.Fatal(err)
	}
}
func (f *registrationFixture) pending(root string) {
	f.t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "operation_id": strings.Repeat("a", 32), "worker_id": f.id, "previous_root": f.a, "target_root": root, "scope_id": "test-scope"})
	if err != nil {
		f.t.Fatal(err)
	}
	if err = os.WriteFile(f.pin+".registration_pending.json", raw, 0600); err != nil {
		f.t.Fatal(err)
	}
}
func assertIncompleteRegistration(t *testing.T, err error, witness string) {
	t.Helper()
	var drift *errProjectRootDrift
	if err == nil || !strings.Contains(fmt.Sprintf("%T", err), "errWorkerRegistrationIncomplete") || errors.As(err, &drift) {
		t.Fatalf("%s: %T: %v", witness, err, err)
	}
	if commandExitCode(err) != 1 {
		t.Fatalf("incomplete exit = %d", commandExitCode(err))
	}
}

func TestWorkerRegister_InverseOrderingCannotLeaseNewCredential(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.a)
	_, err := f.run(false)
	if err == nil {
		t.Fatal("registration in repo B inherited repo A pin without explicit rebind")
	}
	for _, path := range []string{f.a, f.b} {
		if !strings.Contains(err.Error(), path) {
			t.Errorf("refusal missing path %q: %v", path, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("refusal performed effects: %v", f.calls)
	}
	raw, _ := os.ReadFile(f.pin)
	if string(raw) != f.a+"\n" {
		t.Fatalf("refusal changed pin: %q", raw)
	}
	if id, _ := workercred.ReadDefaultWorkerID(); id != "" {
		t.Fatalf("refusal wrote default pointer: %q", id)
	}
	if _, _, err := selectEffectiveWorkerCredentialBeforeSpawn(f.a); err == nil {
		t.Fatal("inverse start acquired new credential after refused registration")
	}
}

func TestWorkerRegister_RebindProjectRoot(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.a)
	f.save = func(workercred.Credential) error {
		raw, _ := os.ReadFile(f.pin)
		if string(raw) != f.b+"\n" {
			t.Fatalf("rebind left stale project_root pin: %q", raw)
		}
		if _, err := os.Stat(f.pin + ".registration_pending.json"); err != nil {
			t.Fatalf("registration marker cleared before credential and pointer finalisation: %v", err)
		}
		return nil
	}
	out, err := f.run(true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Rebound worker") || !strings.Contains(out, f.a) || !strings.Contains(out, f.b) {
		t.Fatalf("missing rebind report: %s", out)
	}
	if _, err := os.Stat(f.pin + ".registration_pending.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful registration retained marker: %v", err)
	}
	if id, _ := workercred.ReadDefaultWorkerID(); id != f.id {
		t.Fatalf("default id = %q", id)
	}
}

func TestWorkerRegister_ProjectRootPinStates(t *testing.T) {
	for _, state := range []string{"missing", "matching", "empty", "relative", "multiline", "symlink", "directory"} {
		t.Run(state, func(t *testing.T) {
			f := newRegistrationFixture(t)
			switch state {
			case "matching":
				f.writePin(f.b)
			case "empty":
				f.writePin("")
			case "relative":
				f.writePin("relative")
			case "multiline":
				f.writePin(f.a + "\n" + f.b)
			case "symlink":
				target := filepath.Join(t.TempDir(), "pin")
				if err := os.WriteFile(target, []byte(f.b+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, f.pin); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(f.pin, 0700); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.run(true)
			valid := state == "missing" || state == "matching"
			if valid {
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := os.ReadFile(f.pin)
				if string(raw) != f.b+"\n" {
					t.Fatalf("registration did not bind root: %q", raw)
				}
			} else if err == nil || len(f.calls) != 0 {
				t.Fatalf("invalid pin was not refused before writes: %v calls=%v", err, f.calls)
			}
		})
	}
}

func TestWorkerRegister_PendingRegistrationBlocksOldCredential(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.b)
	f.pending(f.b)
	c := workercred.Credential{WorkerID: f.id, AccessToken: "old-access", RefreshToken: "old-refresh"}
	c.SetScope("test-scope")
	raw, _ := json.Marshal(c)
	t.Setenv("WEFT_WORKER_CREDENTIAL", string(raw))
	_, pending, err := selectEffectiveWorkerCredentialBeforeSpawn(f.b)
	assertIncompleteRegistration(t, err, "pending registration allowed old credential behind target pin")
	if pending != nil {
		t.Fatal("pending registration reached root derivation")
	}
	if _, err := ReadWorkerProjectRootPin(f.id); err == nil {
		t.Fatal("inspection concealed pending registration")
	}
}

func TestWorkerRegister_PendingRegistrationBlocksDerivation(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(fmt.Sprint(cached), func(t *testing.T) {
			f := newRegistrationFixture(t)
			f.writePin(f.a)
			f.pending(f.b)
			c := registrationStoredCredential(f.id, "old-access")
			raw, _ := json.Marshal(c)
			t.Setenv("WEFT_WORKER_CREDENTIAL", string(raw))
			if cached {
				child := registrationStoredCredential(deriveRootScopedWorkerID(f.id, f.b), "child-access")
				if err := workercred.NewFileCredentialSource(child.WorkerID).Save(child); err != nil {
					t.Fatal(err)
				}
				pin, _ := workerPinPathFn(child.WorkerID)
				if err := writeWorkerProjectRootPin(pin, f.b); err != nil {
					t.Fatal(err)
				}
			}
			selected, pending, err := selectEffectiveWorkerCredentialBeforeSpawn(f.b)
			if pending != nil {
				t.Fatal("pending registration reached root derivation")
			}
			if selected.derived {
				t.Fatal("pending registration selected cached child")
			}
			assertIncompleteRegistration(t, err, "pending registration did not refuse drift non-drift")
		})
	}
}

func TestWorkerRegister_PendingRetryAndLifecycleCommands(t *testing.T) {
	f := newRegistrationFixture(t)
	f.writePin(f.b)
	f.pending(f.b)
	for _, run := range []func() error{
		func() error { _, err := f.run(false); return err },
		func() error { return runWorkerRefresh(&cobra.Command{}, f.id) },
		func() error { return runWorkerRevoke(&cobra.Command{}, f.id) },
	} {
		assertIncompleteRegistration(t, run(), "pending command bypassed marker")
		if len(f.calls) != 0 {
			t.Fatalf("pending refusal performed effects: %v", f.calls)
		}
	}
	_, err := f.run(true)
	if err != nil {
		t.Fatalf("same-target retry: %v", err)
	}
	if _, err := os.Stat(f.pin + ".registration_pending.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry retained marker: %v", err)
	}
}

func TestWorkerRegister_RejectsCredentialEnvOverride(t *testing.T) {
	f := newRegistrationFixture(t)
	t.Setenv("WEFT_WORKER_CREDENTIAL", "override")
	_, err := f.run(false)
	if err == nil || !strings.Contains(err.Error(), "unset WEFT_WORKER_CREDENTIAL") || len(f.calls) != 0 {
		t.Fatalf("env override not refused before writes: %v %v", err, f.calls)
	}
}

func TestWorkerRegister_HelpExplainsConditionalTenant(t *testing.T) {
	if workerRegisterCmd.Flags().Lookup("rebind-project-root") == nil {
		t.Fatal("register help lacks explicit root rebind flag")
	}
	if !strings.Contains(workerRegisterCmd.Long, "multiple tenants") || !strings.Contains(workerRegisterCmd.Long, "no tenant claim") {
		t.Fatal("register help does not explain conditional tenant requirement")
	}
}
