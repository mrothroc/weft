package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/auth"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	workercred "wefthq.dev/weft/internal/worker"
)

func TestWorkerRegisterCommandRegistered(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"worker", "register", "--help"})
	if err != nil {
		t.Fatalf("find worker register: %v", err)
	}
	if cmd == nil || cmd.Name() != "register" {
		t.Fatalf("worker register command not registered: %#v", cmd)
	}
}

func TestWorkerLifecycleCommandsRegistered(t *testing.T) {
	for _, args := range [][]string{
		{"worker", "list", "--help"},
		{"worker", "refresh", "--help"},
		{"worker", "revoke", "--help"},
	} {
		cmd, _, err := rootCmd.Find(args)
		if err != nil {
			t.Fatalf("find %v: %v", args, err)
		}
		if cmd == nil || cmd.Name() != args[1] {
			t.Fatalf("worker %s command not registered: %#v", args[1], cmd)
		}
	}
}

func TestWorkerRegisterViaOperatorBackend(t *testing.T) {
	capacityLookup(t, "codex")
	t.Chdir(capacityProject(t, capacityYAML))
	origAuthFactory := newWorkerRegisterAuthClient
	origCredentialSource := newWorkerCredentialSource
	origVersion := Version
	defer func() {
		newWorkerRegisterAuthClient = origAuthFactory
		newWorkerCredentialSource = origCredentialSource
		Version = origVersion
	}()
	t.Setenv("HOME", t.TempDir())

	token := makeJWT(t, map[string]any{"tenant_id": "test-tenant"})
	source := &capturingWorkerCredentialSource{}
	var sourceWorkerID string
	newWorkerCredentialSource = func(workerID string) workercred.Source {
		sourceWorkerID = workerID
		return source
	}
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		return &mockAuthClient{session: &auth.Session{
			IDToken:   token,
			ExpiresAt: time.Now().Add(time.Hour),
		}}, func() {}, nil
	}
	Version = "test-version"

	stubWorkerOperators(t, workerOperatorStubs{
		register: func(_ context.Context, identity coreworker.WorkerIdentity, _ string) (string, error) {
			if identity.WorkerID == "" {
				t.Fatal("register identity missing worker_id")
			}
			if want := []string{"codex"}; !slices.Equal(identity.Engines, want) {
				t.Fatalf("engines = %v, want %v", identity.Engines, want)
			}
			if identity.Version != "test-version" {
				t.Fatalf("version = %q, want test-version", identity.Version)
			}
			if identity.MaxParallel <= 0 {
				t.Fatalf("max_parallel = %d, want positive", identity.MaxParallel)
			}
			if identity.Labels[coreworker.ProjectRootLabel] == "" {
				t.Fatalf("labels missing %q: %v", coreworker.ProjectRootLabel, identity.Labels)
			}
			return "worker-123", nil
		},
		mint: func(_ context.Context, workerID, scopeID string) (workercred.Credential, error) {
			if workerID != "worker-123" {
				t.Fatalf("mint worker_id = %q, want worker-123", workerID)
			}
			if scopeID != "test-tenant" {
				t.Fatalf("mint tenant_id = %q, want test-tenant", scopeID)
			}
			credential := workercred.Credential{
				AccessToken:       "worker-access",
				AccessTokenExpiry: time.Now().Add(10 * time.Minute),
				RefreshToken:      "worker-refresh",
				WorkerID:          "worker-123",
			}
			credential.SetScope("test-tenant")
			return credential, nil
		},
	})

	cmd := &cobra.Command{}
	cmd.Flags().String("tenant", "", "")
	if err := cmd.Flags().Set("tenant", "test-tenant"); err != nil {
		t.Fatalf("set tenant flag: %v", err)
	}
	var stdout, stderr bytes.Buffer
	cmd.SetContext(context.Background())
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	bindProcessProject(t)
	if err := workerRegisterCmd.RunE(cmd, nil); err != nil {
		t.Fatalf("worker register: %v", err)
	}

	if got := strings.TrimSpace(stdout.String()); got != "" {
		t.Fatalf("stdout = %q, want empty without WEFT_WORKER_STDOUT=on", got)
	}
	if sourceWorkerID != "worker-123" {
		t.Fatalf("credential source worker_id = %q, want worker-123", sourceWorkerID)
	}
	if source.saved.AccessToken != "worker-access" {
		t.Fatalf("saved access_token = %q, want worker-access", source.saved.AccessToken)
	}
	if source.saved.RefreshToken != "worker-refresh" {
		t.Fatalf("saved refresh_token = %q, want worker-refresh", source.saved.RefreshToken)
	}
	if source.saved.WorkerID != "worker-123" {
		t.Fatalf("saved worker_id = %q, want worker-123", source.saved.WorkerID)
	}
	if source.saved.GetScope() != "test-tenant" {
		t.Fatalf("saved tenant_id = %q, want test-tenant", source.saved.GetScope())
	}

	instructions := stderr.String()
	if !strings.Contains(instructions, "Saved worker credential for worker-123.") {
		t.Fatalf("stderr missing saved instruction: %q", instructions)
	}
	if !strings.Contains(instructions, "weft worker start") {
		t.Fatalf("stderr missing worker start instruction: %q", instructions)
	}
}

func TestWorkerRegisterStdoutCompatibility(t *testing.T) {
	capacityLookup(t, "codex")
	t.Chdir(capacityProject(t, capacityYAML))
	origAuthFactory := newWorkerRegisterAuthClient
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerRegisterAuthClient = origAuthFactory
		newWorkerCredentialSource = origCredentialSource
	}()
	t.Setenv("HOME", t.TempDir())

	source := &capturingWorkerCredentialSource{}
	newWorkerCredentialSource = func(workerID string) workercred.Source {
		return source
	}
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		return &mockAuthClient{session: &auth.Session{
			IDToken:   makeJWT(t, map[string]any{"tenant_id": "test-tenant"}),
			ExpiresAt: time.Now().Add(time.Hour),
		}}, func() {}, nil
	}
	stubWorkerOperators(t, workerOperatorStubs{
		register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
			return "worker-stdout", nil
		},
		mint: func(_ context.Context, workerID, scopeID string) (workercred.Credential, error) {
			credential := workercred.Credential{
				AccessToken:       "worker-access",
				AccessTokenExpiry: time.Now().Add(10 * time.Minute),
				RefreshToken:      "worker-refresh",
				WorkerID:          workerID,
			}
			credential.SetScope(scopeID)
			return credential, nil
		},
	})
	t.Setenv("WEFT_WORKER_STDOUT", "on")

	cmd := &cobra.Command{}
	cmd.Flags().String("tenant", "", "")
	if err := cmd.Flags().Set("tenant", "test-tenant"); err != nil {
		t.Fatalf("set tenant flag: %v", err)
	}
	var stdout, stderr bytes.Buffer
	cmd.SetContext(context.Background())
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	bindProcessProject(t)
	if err := workerRegisterCmd.RunE(cmd, nil); err != nil {
		t.Fatalf("worker register: %v", err)
	}

	var credential workercred.Credential
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &credential); err != nil {
		t.Fatalf("stdout is not credential JSON: %v\n%s", err, stdout.String())
	}
	if credential.WorkerID != "worker-stdout" {
		t.Fatalf("stdout worker_id = %q, want worker-stdout", credential.WorkerID)
	}
	if source.saved.WorkerID != "worker-stdout" {
		t.Fatalf("saved worker_id = %q, want worker-stdout", source.saved.WorkerID)
	}
}

// TestWorkerListViaOperatorBackend covers the operator credential-listing route
// (runWorkerListOperator), which is no longer bound to the `weft worker list`
// command — that command now renders the local pool roster
// (runWorkerListRoster). This keeps the operator route exercised.
func TestWorkerListViaOperatorBackend(t *testing.T) {
	lastSeen := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	stubWorkerOperators(t, workerOperatorStubs{
		list: func(context.Context) ([]daemonproto.WorkerListItem, error) {
			return []daemonproto.WorkerListItem{{
				WorkerID: "worker-list",
				ScopeID:  "test-tenant",
				LastSeen: &lastSeen,
				Revoked:  false,
			}}, nil
		},
	})

	cmd := &cobra.Command{}
	var stdout bytes.Buffer
	cmd.SetContext(context.Background())
	cmd.SetOut(&stdout)

	if err := runWorkerListOperator(cmd); err != nil {
		t.Fatalf("operator worker list: %v", err)
	}
	output := stdout.String()
	for _, want := range []string{"WORKER_ID", "SCOPE_ID", "LAST_SEEN", "REVOKED", "worker-list", "test-tenant", "false"} {
		if !strings.Contains(output, want) {
			t.Fatalf("worker list output missing %q:\n%s", want, output)
		}
	}
}

// TestWorkerRefreshRotatesStoredCredential verifies `weft worker refresh`
// loads the stored credential, routes the rotation through the cloud daemon
// plugin (worker_refresh_stored) carrying the stored worker_id/refresh_token/
// scope_id, and saves the rotated credential the plugin returns. There is NO
// raw remote-provider HTTP from the host refresh path — the operator op is stubbed at the
// daemon-route boundary, exactly as register/mint/revoke/list are.
func TestWorkerRefreshRotatesStoredCredential(t *testing.T) {
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerCredentialSource = origCredentialSource
	}()

	source := &capturingWorkerCredentialSource{saved: workercred.Credential{
		AccessToken:       "old-access",
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "old-refresh",
		WorkerID:          "worker-refresh",
		Attributes:        map[string]string{"tenant_id": "test-tenant"},
	}}
	newWorkerCredentialSource = func(workerID string) workercred.Source {
		if workerID != "worker-refresh" {
			t.Fatalf("credential source worker_id = %q, want worker-refresh", workerID)
		}
		return source
	}

	var gotCred workercred.Credential
	stubWorkerOperators(t, workerOperatorStubs{
		refreshStored: func(_ context.Context, credential workercred.Credential) (workercred.Credential, error) {
			gotCred = credential
			rotated := workercred.Credential{
				AccessToken:       "new-access",
				AccessTokenExpiry: time.Now().Add(900 * time.Second),
				RefreshToken:      "new-refresh",
				WorkerID:          "worker-refresh",
			}
			rotated.SetScope("test-tenant")
			return rotated, nil
		},
	})

	cmd := &cobra.Command{}
	var stdout bytes.Buffer
	cmd.SetContext(context.Background())
	cmd.SetOut(&stdout)

	if err := workerRefreshCmd.RunE(cmd, []string{"worker-refresh"}); err != nil {
		t.Fatalf("worker refresh: %v", err)
	}
	// The operator op must receive the STORED credential's identity material.
	if gotCred.WorkerID != "worker-refresh" {
		t.Fatalf("operator refresh worker_id = %q, want worker-refresh", gotCred.WorkerID)
	}
	if gotCred.RefreshToken != "old-refresh" {
		t.Fatalf("operator refresh refresh_token = %q, want old-refresh", gotCred.RefreshToken)
	}
	if gotCred.GetScope() != "test-tenant" {
		t.Fatalf("operator refresh tenant = %q, want test-tenant", gotCred.GetScope())
	}
	if source.saved.AccessToken != "new-access" {
		t.Fatalf("saved access_token = %q, want new-access", source.saved.AccessToken)
	}
	if source.saved.RefreshToken != "new-refresh" {
		t.Fatalf("saved refresh_token = %q, want new-refresh", source.saved.RefreshToken)
	}
	if !strings.Contains(stdout.String(), "Refreshed worker credential for worker-refresh.") {
		t.Fatalf("stdout missing refresh confirmation: %q", stdout.String())
	}
}

func TestWorkerRefreshRejectsMismatchedWorkerID(t *testing.T) {
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerCredentialSource = origCredentialSource
	}()

	source := &capturingWorkerCredentialSource{saved: workercred.Credential{
		AccessToken:       "old-access",
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "old-refresh",
		WorkerID:          "worker-refresh",
		Attributes:        map[string]string{"tenant_id": "test-tenant"},
	}}
	newWorkerCredentialSource = func(workerID string) workercred.Source {
		if workerID != "worker-refresh" {
			t.Fatalf("credential source worker_id = %q, want worker-refresh", workerID)
		}
		return source
	}

	stubWorkerOperators(t, workerOperatorStubs{
		refreshStored: func(_ context.Context, credential workercred.Credential) (workercred.Credential, error) {
			rotated := workercred.Credential{
				AccessToken:       "new-access",
				AccessTokenExpiry: time.Now().Add(900 * time.Second),
				RefreshToken:      "new-refresh",
				WorkerID:          "worker-evil",
			}
			rotated.SetScope(credential.GetScope())
			return rotated, nil
		},
	})

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)

	err := workerRefreshCmd.RunE(cmd, []string{"worker-refresh"})
	if err == nil {
		t.Fatal("worker refresh succeeded, want worker_id mismatch error")
	}
	if !strings.Contains(err.Error(), `refreshed credential worker_id "worker-evil" does not match requested worker "worker-refresh"`) {
		t.Fatalf("worker refresh error = %q, want worker_id mismatch", err.Error())
	}
	if source.saved.AccessToken != "old-access" {
		t.Fatalf("saved access_token = %q, want old-access", source.saved.AccessToken)
	}
}

func TestWorkerRefreshRejectsMismatchedTenant(t *testing.T) {
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerCredentialSource = origCredentialSource
	}()

	source := &capturingWorkerCredentialSource{saved: workercred.Credential{
		AccessToken:       "old-access",
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "old-refresh",
		WorkerID:          "worker-refresh",
		Attributes:        map[string]string{"tenant_id": "test-tenant"},
	}}
	newWorkerCredentialSource = func(workerID string) workercred.Source {
		if workerID != "worker-refresh" {
			t.Fatalf("credential source worker_id = %q, want worker-refresh", workerID)
		}
		return source
	}

	stubWorkerOperators(t, workerOperatorStubs{
		refreshStored: func(_ context.Context, credential workercred.Credential) (workercred.Credential, error) {
			rotated := workercred.Credential{
				AccessToken:       "new-access",
				AccessTokenExpiry: time.Now().Add(900 * time.Second),
				RefreshToken:      "new-refresh",
				WorkerID:          credential.WorkerID,
			}
			rotated.SetScope("evil-tenant")
			return rotated, nil
		},
	})

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)

	err := workerRefreshCmd.RunE(cmd, []string{"worker-refresh"})
	if err == nil {
		t.Fatal("worker refresh succeeded, want tenant mismatch error")
	}
	if !strings.Contains(err.Error(), `refreshed credential tenant "evil-tenant" does not match stored tenant "test-tenant"`) {
		t.Fatalf("worker refresh error = %q, want tenant mismatch", err.Error())
	}
	if source.saved.AccessToken != "old-access" {
		t.Fatalf("saved access_token = %q, want old-access", source.saved.AccessToken)
	}
}

func TestWorkerRevokeDeletesRemoteAndLocalCredential(t *testing.T) {
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerCredentialSource = origCredentialSource
	}()
	t.Setenv("HOME", t.TempDir())

	source := &capturingWorkerCredentialSource{saved: workercred.Credential{
		AccessToken:       "worker-access",
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "worker-refresh",
		WorkerID:          "worker-revoke",
		Attributes:        map[string]string{"tenant_id": "test-tenant"},
	}}
	newWorkerCredentialSource = func(workerID string) workercred.Source {
		if workerID != "worker-revoke" {
			t.Fatalf("credential source worker_id = %q, want worker-revoke", workerID)
		}
		return source
	}
	var revokedWorkerID string
	stubWorkerOperators(t, workerOperatorStubs{
		revoke: func(_ context.Context, workerID string) error {
			revokedWorkerID = workerID
			return nil
		},
	})

	cmd := &cobra.Command{}
	var stdout bytes.Buffer
	cmd.SetContext(context.Background())
	cmd.SetOut(&stdout)

	if err := workerRevokeCmd.RunE(cmd, []string{"worker-revoke"}); err != nil {
		t.Fatalf("worker revoke: %v", err)
	}
	if !source.deleted {
		t.Fatal("local credential was not deleted")
	}
	if revokedWorkerID != "worker-revoke" {
		t.Fatalf("remote revoke worker_id = %q, want worker-revoke", revokedWorkerID)
	}
	if !strings.Contains(stdout.String(), "Revoked worker credential for worker-revoke.") {
		t.Fatalf("stdout missing revoke confirmation: %q", stdout.String())
	}
}

type capturingWorkerCredentialSource struct {
	saved   workercred.Credential
	deleted bool
}

func (s *capturingWorkerCredentialSource) Load() (workercred.Credential, error) {
	if s.deleted {
		return workercred.Credential{}, errors.New("credential deleted")
	}
	return s.saved, nil
}

func (s *capturingWorkerCredentialSource) Save(credential workercred.Credential) error {
	s.saved = credential
	return nil
}

func (s *capturingWorkerCredentialSource) Delete() error {
	s.deleted = true
	s.saved = workercred.Credential{}
	return nil
}

type workerOperatorStubs struct {
	register      func(context.Context, coreworker.WorkerIdentity, string) (string, error)
	mint          func(context.Context, string, string) (workercred.Credential, error)
	list          func(context.Context) ([]daemonproto.WorkerListItem, error)
	revoke        func(context.Context, string) error
	refreshStored func(context.Context, workercred.Credential) (workercred.Credential, error)
}

func stubWorkerOperators(t *testing.T, stubs workerOperatorStubs) {
	t.Helper()
	origRegister := operatorRegisterWorker
	origMint := operatorMintCredential
	origList := operatorListWorkers
	origRevoke := operatorRevokeCredential
	origRefreshStored := operatorRefreshStoredCredential
	t.Cleanup(func() {
		operatorRegisterWorker = origRegister
		operatorMintCredential = origMint
		operatorListWorkers = origList
		operatorRevokeCredential = origRevoke
		operatorRefreshStoredCredential = origRefreshStored
	})
	if stubs.register != nil {
		operatorRegisterWorker = stubs.register
	}
	if stubs.mint != nil {
		operatorMintCredential = stubs.mint
	}
	if stubs.list != nil {
		operatorListWorkers = stubs.list
	}
	if stubs.revoke != nil {
		operatorRevokeCredential = stubs.revoke
	}
	if stubs.refreshStored != nil {
		operatorRefreshStoredCredential = stubs.refreshStored
	}
}

// TestWorkerRegister_DefaultsTenantFromJWTTokenClaim verifies the happy
// path: `weft worker register` (no flags) succeeds when the session id_token
// JWT carries a tenant_id claim (Session.TenantID has been removed; JWT claim
// is the primary resolution path).
func TestWorkerRegister_DefaultsTenantFromJWTTokenClaim(t *testing.T) {
	capacityLookup(t, "codex")
	t.Chdir(capacityProject(t, capacityYAML))
	origAuthFactory := newWorkerRegisterAuthClient
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerRegisterAuthClient = origAuthFactory
		newWorkerCredentialSource = origCredentialSource
	}()
	t.Setenv("HOME", t.TempDir())

	jwtToken := makeJWT(t, map[string]any{"tenant_id": "session-tenant"})
	source := &capturingWorkerCredentialSource{}
	newWorkerCredentialSource = func(string) workercred.Source { return source }
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		return &mockAuthClient{session: &auth.Session{
			IDToken:   jwtToken,
			ExpiresAt: time.Now().Add(time.Hour),
		}}, func() {}, nil
	}

	var sawTenant string
	stubWorkerOperators(t, workerOperatorStubs{
		register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
			return "w-default", nil
		},
		mint: func(_ context.Context, workerID, scopeID string) (workercred.Credential, error) {
			sawTenant = scopeID
			credential := workercred.Credential{
				AccessToken:       "access-fixture-token",
				AccessTokenExpiry: time.Now().Add(10 * time.Minute),
				RefreshToken:      "refresh-fixture-token",
				WorkerID:          workerID,
			}
			credential.SetScope(scopeID)
			return credential, nil
		},
	})

	// Empty --tenant flag must trigger the session-tenant fallback.
	cmd := &cobra.Command{}
	cmd.Flags().String("tenant", "", "")
	cmd.SetContext(context.Background())
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	cmd.SetOut(&bytes.Buffer{})

	bindProcessProject(t)
	if err := workerRegisterCmd.RunE(cmd, nil); err != nil {
		t.Fatalf("worker register: %v", err)
	}
	if sawTenant != "session-tenant" {
		t.Fatalf("mint tenant_id = %q, want session-tenant (auto-default)", sawTenant)
	}
	if source.saved.GetScope() != "session-tenant" {
		t.Fatalf("saved tenant = %q, want session-tenant", source.saved.GetScope())
	}
}

// TestWorkerRegister_DefaultsTenantFromJWTClaim covers the paste-token path:
// Session.TenantID is empty but the IDToken JWT carries `tenant_id`.
func TestWorkerRegister_DefaultsTenantFromJWTClaim(t *testing.T) {
	capacityLookup(t, "codex")
	t.Chdir(capacityProject(t, capacityYAML))
	origAuthFactory := newWorkerRegisterAuthClient
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerRegisterAuthClient = origAuthFactory
		newWorkerCredentialSource = origCredentialSource
	}()
	t.Setenv("HOME", t.TempDir())

	idToken := makeJWT(t, map[string]any{"tenant_id": "claim-tenant"})
	source := &capturingWorkerCredentialSource{}
	newWorkerCredentialSource = func(string) workercred.Source { return source }
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		return &mockAuthClient{session: &auth.Session{
			IDToken:   idToken,
			ExpiresAt: time.Now().Add(time.Hour),
		}}, func() {}, nil
	}

	var sawTenant string
	stubWorkerOperators(t, workerOperatorStubs{
		register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
			return "w-claim", nil
		},
		mint: func(_ context.Context, workerID, scopeID string) (workercred.Credential, error) {
			sawTenant = scopeID
			credential := workercred.Credential{
				AccessToken:       "access-fixture-token",
				AccessTokenExpiry: time.Now().Add(10 * time.Minute),
				RefreshToken:      "refresh-fixture-token",
				WorkerID:          workerID,
			}
			credential.SetScope(scopeID)
			return credential, nil
		},
	})

	cmd := &cobra.Command{}
	cmd.Flags().String("tenant", "", "")
	cmd.SetContext(context.Background())
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetOut(&bytes.Buffer{})

	bindProcessProject(t)
	if err := workerRegisterCmd.RunE(cmd, nil); err != nil {
		t.Fatalf("worker register: %v", err)
	}
	if sawTenant != "claim-tenant" {
		t.Fatalf("mint tenant_id = %q, want claim-tenant (JWT fallback)", sawTenant)
	}
}

// TestWorkerRegister_ExplicitTenantOverridesSession ensures an explicit
// --tenant=<id> still wins over whatever the session says.
func TestWorkerRegister_ExplicitTenantOverridesSession(t *testing.T) {
	capacityLookup(t, "codex")
	t.Chdir(capacityProject(t, capacityYAML))
	origAuthFactory := newWorkerRegisterAuthClient
	origCredentialSource := newWorkerCredentialSource
	defer func() {
		newWorkerRegisterAuthClient = origAuthFactory
		newWorkerCredentialSource = origCredentialSource
	}()
	t.Setenv("HOME", t.TempDir())

	source := &capturingWorkerCredentialSource{}
	newWorkerCredentialSource = func(string) workercred.Source { return source }
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		return &mockAuthClient{session: &auth.Session{
			IDToken:   makeJWT(t, map[string]any{"tenant_id": "session-tenant"}),
			ExpiresAt: time.Now().Add(time.Hour),
		}}, func() {}, nil
	}

	var sawTenant string
	stubWorkerOperators(t, workerOperatorStubs{
		register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
			return "w-x", nil
		},
		mint: func(_ context.Context, workerID, scopeID string) (workercred.Credential, error) {
			sawTenant = scopeID
			credential := workercred.Credential{
				AccessToken:       "access-fixture-token",
				AccessTokenExpiry: time.Now().Add(10 * time.Minute),
				RefreshToken:      "refresh-fixture-token",
				WorkerID:          workerID,
			}
			credential.SetScope(scopeID)
			return credential, nil
		},
	})

	cmd := &cobra.Command{}
	cmd.Flags().String("tenant", "", "")
	if err := cmd.Flags().Set("tenant", "explicit-tenant"); err != nil {
		t.Fatalf("set tenant: %v", err)
	}
	cmd.SetContext(context.Background())
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetOut(&bytes.Buffer{})

	bindProcessProject(t)
	if err := workerRegisterCmd.RunE(cmd, nil); err != nil {
		t.Fatalf("worker register: %v", err)
	}
	if sawTenant != "explicit-tenant" {
		t.Fatalf("mint tenant_id = %q, want explicit-tenant (explicit override)", sawTenant)
	}
}

// TestWorkerRegister_AmbiguousTenantsRequireFlag verifies the operator gets a
// list of choices and a clear ask for --tenant when the session is ambiguous.
func TestWorkerRegister_AmbiguousTenantsRequireFlag(t *testing.T) {
	origAuthFactory := newWorkerRegisterAuthClient
	defer func() { newWorkerRegisterAuthClient = origAuthFactory }()

	idToken := makeJWT(t, map[string]any{"tenant_ids": []string{"t-b", "t-a"}})
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		return &mockAuthClient{session: &auth.Session{
			IDToken:   idToken,
			ExpiresAt: time.Now().Add(time.Hour),
		}}, func() {}, nil
	}

	cmd := &cobra.Command{}
	cmd.Flags().String("tenant", "", "")
	cmd.SetContext(context.Background())
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetOut(&bytes.Buffer{})

	bindProcessProject(t)
	err := workerRegisterCmd.RunE(cmd, nil)
	if err == nil {
		t.Fatal("expected ambiguous tenant error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "multiple tenants") {
		t.Errorf("error missing 'multiple tenants': %q", msg)
	}
	if !strings.Contains(msg, "t-a") || !strings.Contains(msg, "t-b") {
		t.Errorf("error missing candidate list: %q", msg)
	}
	if !strings.Contains(msg, "--tenant=") {
		t.Errorf("error missing actionable flag hint: %q", msg)
	}
	// Order must be deterministic (sorted).
	if strings.Index(msg, "t-a") > strings.Index(msg, "t-b") {
		t.Errorf("candidate order not sorted: %q", msg)
	}
}

// TestWorkerRegister_NoSessionReturnsExistingError covers the spec requirement
// that decode failures (or absent sessions) keep the original "required flag"
// message so the user gets the same actionable text as before.
func TestWorkerRegister_NoSessionReturnsExistingError(t *testing.T) {
	origAuthFactory := newWorkerRegisterAuthClient
	defer func() { newWorkerRegisterAuthClient = origAuthFactory }()

	// Session present (so token check passes) but no tenant claim or field.
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		return &mockAuthClient{session: &auth.Session{
			IDToken:   "not-a-jwt",
			ExpiresAt: time.Now().Add(time.Hour),
		}}, func() {}, nil
	}

	cmd := &cobra.Command{}
	cmd.Flags().String("tenant", "", "")
	cmd.SetContext(context.Background())
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetOut(&bytes.Buffer{})

	bindProcessProject(t)
	err := workerRegisterCmd.RunE(cmd, nil)
	if err == nil {
		t.Fatal("expected required-flag error")
	}
	if err.Error() != "--tenant is required" {
		t.Errorf("error = %q, want %q", err.Error(), "--tenant is required")
	}
}
