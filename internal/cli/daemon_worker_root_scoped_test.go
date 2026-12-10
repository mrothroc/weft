package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/workerscope"
)

const (
	rootScopedBaseWorkerID     = "base-worker"
	rootScopedScopeID          = "T1"
	rootScopedRepoA            = "/repo-a"
	rootScopedRepoB            = "/repo-b"
	rootScopedRepoAFingerprint = "4c75391f9e8db37b"
	rootScopedRepoBFingerprint = "e8d9f6353f39b63c"
)

func TestComputeRootFingerprint_DeterministicAndMatchesPhase1(t *testing.T) {
	got := computeRootFingerprint(rootScopedBaseWorkerID, rootScopedRepoA)
	if got != rootScopedRepoAFingerprint {
		t.Fatalf("fingerprint = %q, want %q", got, rootScopedRepoAFingerprint)
	}
	if again := computeRootFingerprint(rootScopedBaseWorkerID, rootScopedRepoA); again != got {
		t.Fatalf("fingerprint not deterministic: first %q, second %q", got, again)
	}
	if other := computeRootFingerprint(rootScopedBaseWorkerID, rootScopedRepoB); other == got {
		t.Fatalf("different roots produced same fingerprint %q", got)
	} else if other != rootScopedRepoBFingerprint {
		t.Fatalf("repo-b fingerprint = %q, want %q", other, rootScopedRepoBFingerprint)
	}
}

func TestDeriveRootScopedWorkerID_Format(t *testing.T) {
	want := rootScopedBaseWorkerID + ".root-" + rootScopedRepoAFingerprint
	if got := deriveRootScopedWorkerID(rootScopedBaseWorkerID, rootScopedRepoA); got != want {
		t.Fatalf("deriveRootScopedWorkerID = %q, want %q", got, want)
	}
}

func TestCompleteRootScopedWorkerCredentialDerivation_DerivesOverDaemonPluginStdioAndPersists(t *testing.T) {
	setupRootScopedSelectorTest(t)
	scope := os.Getenv(workerscope.ScopeEnv)
	if !workerscope.ValidScope(scope) {
		t.Fatalf("invalid TestMain worker scope %q", scope)
	}
	baseID := "weft-test-worker-" + scope
	baseCred := rootScopedTestCredential(baseID, "root-scope-base-access-token")
	setRootScopedCredentialEnv(t, baseCred)
	mustWriteWorkerPin(t, baseID, rootScopedRepoA)

	derivedID := deriveRootScopedWorkerID(baseID, rootScopedRepoB)
	preSelected, pending, err := selectEffectiveWorkerCredentialBeforeSpawn(rootScopedRepoB)
	if err != nil {
		t.Fatalf("selectEffectiveWorkerCredentialBeforeSpawn: %v", err)
	}
	if pending == nil {
		t.Fatal("pending derivation is nil, want stdio derive path")
	}
	if preSelected.credential.WorkerID != baseID {
		t.Fatalf("preSelected WorkerID = %q, want base %q", preSelected.credential.WorkerID, baseID)
	}

	childCred := rootScopedTestCredential(derivedID, "root-scope-child-access-token")
	transport := &rootScopedDeriveTransport{
		t: t,
		result: daemonproto.WorkerDeriveRootCredentialResult{
			Credential:      childCred,
			WorkerID:        derivedID,
			RootFingerprint: computeRootFingerprint(baseID, rootScopedRepoB),
			ParentWorkerID:  baseID,
		},
	}
	pm := newRootScopedDerivePluginManager(t, transport)

	selected, err := completeRootScopedWorkerCredentialDerivation(context.Background(), plugin.NewComponentRouter(pm), rootScopedRepoB, pending)
	if err != nil {
		t.Fatalf("completeRootScopedWorkerCredentialDerivation: %v", err)
	}
	if transport.method != daemonproto.MethodWorkerDeriveRootCredential {
		t.Fatalf("method = %q, want %q", transport.method, daemonproto.MethodWorkerDeriveRootCredential)
	}
	if transport.projectRoot != rootScopedRepoB {
		t.Fatalf("project_root = %q, want %q", transport.projectRoot, rootScopedRepoB)
	}
	if selected.credential.WorkerID != derivedID || selected.credential.AccessToken != childCred.AccessToken {
		t.Fatalf("selected credential = %#v, want child %#v", selected.credential, childCred)
	}
	assertWorkerPin(t, derivedID, rootScopedRepoB)

	if err := os.Unsetenv(workercred.EnvCredentialVariable); err != nil {
		t.Fatalf("unset %s: %v", workercred.EnvCredentialVariable, err)
	}
	saved, err := workercred.NewDefaultLoadChainNoEnv(derivedID).Load()
	if err != nil {
		t.Fatalf("load saved child credential: %v", err)
	}
	if saved.WorkerID != derivedID || saved.AccessToken != childCred.AccessToken {
		t.Fatalf("saved credential = %#v, want derived child credential", saved)
	}
}

func TestCompleteRootScopedWorkerCredentialDerivation_FingerprintMismatchFailsClosed(t *testing.T) {
	setupRootScopedSelectorTest(t)
	scope := os.Getenv(workerscope.ScopeEnv)
	if !workerscope.ValidScope(scope) {
		t.Fatalf("invalid TestMain worker scope %q", scope)
	}
	baseID := "weft-test-worker-" + scope
	baseCred := rootScopedTestCredential(baseID, "root-scope-base-access-token")
	setRootScopedCredentialEnv(t, baseCred)
	mustWriteWorkerPin(t, baseID, rootScopedRepoA)

	derivedID := deriveRootScopedWorkerID(baseID, rootScopedRepoB)
	_, pending, err := selectEffectiveWorkerCredentialBeforeSpawn(rootScopedRepoB)
	if err != nil {
		t.Fatalf("selectEffectiveWorkerCredentialBeforeSpawn: %v", err)
	}
	if pending == nil {
		t.Fatal("pending derivation is nil, want stdio derive path")
	}

	transport := &rootScopedDeriveTransport{
		t: t,
		result: daemonproto.WorkerDeriveRootCredentialResult{
			Credential:      rootScopedTestCredential(derivedID, "root-scope-child-access-token"),
			WorkerID:        derivedID,
			RootFingerprint: "wrong-fingerprint",
			ParentWorkerID:  baseID,
		},
	}
	pm := newRootScopedDerivePluginManager(t, transport)

	_, err = completeRootScopedWorkerCredentialDerivation(context.Background(), plugin.NewComponentRouter(pm), rootScopedRepoB, pending)
	if err == nil {
		t.Fatal("expected fingerprint mismatch error")
	}
	if !strings.Contains(err.Error(), "root_fingerprint") {
		t.Fatalf("error = %q, want root_fingerprint mismatch", err.Error())
	}
	assertNoWorkerPin(t, derivedID)
	if _, err := workercred.NewDefaultLoadChainNoEnv(derivedID).Load(); err == nil {
		t.Fatal("derived credential was persisted despite fingerprint mismatch")
	}
}

func setupRootScopedSelectorTest(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	withTempPinDir(t)
}

func rootScopedTestCredential(workerID, accessToken string) workercred.Credential {
	return workercred.Credential{
		AccessToken:       accessToken,
		AccessTokenExpiry: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		RefreshToken:      "RT_" + workerID,
		WorkerID:          workerID,
		Attributes:        map[string]string{"tenant_id": rootScopedScopeID},
	}
}

func setRootScopedCredentialEnv(t *testing.T, credential workercred.Credential) {
	t.Helper()
	raw, err := json.Marshal(credential)
	if err != nil {
		t.Fatalf("marshal credential: %v", err)
	}
	t.Setenv(workercred.EnvCredentialVariable, string(raw))
}

func mustWriteWorkerPin(t *testing.T, workerID, root string) {
	t.Helper()
	pinPath, err := workerPinPathFn(workerID)
	if err != nil {
		t.Fatalf("workerPinPathFn(%q): %v", workerID, err)
	}
	if err := os.MkdirAll(filepath.Dir(pinPath), 0o700); err != nil {
		t.Fatalf("mkdir pin dir: %v", err)
	}
	if err := os.WriteFile(pinPath, []byte(root+"\n"), 0o600); err != nil {
		t.Fatalf("write pin: %v", err)
	}
}

func assertWorkerPin(t *testing.T, workerID, wantRoot string) {
	t.Helper()
	got, err := ReadWorkerProjectRootPin(workerID)
	if err != nil {
		t.Fatalf("ReadWorkerProjectRootPin(%q): %v", workerID, err)
	}
	if got != wantRoot {
		t.Fatalf("pin for %s = %q, want %q", workerID, got, wantRoot)
	}
}

func assertNoWorkerPin(t *testing.T, workerID string) {
	t.Helper()
	pinPath, err := workerPinPathFn(workerID)
	if err != nil {
		t.Fatalf("workerPinPathFn(%q): %v", workerID, err)
	}
	if _, err := os.Stat(pinPath); err == nil {
		t.Fatalf("pin exists for %s at %s, want missing", workerID, pinPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat derived pin: %v", err)
	}
}

type rootScopedDeriveTransport struct {
	t           *testing.T
	result      daemonproto.WorkerDeriveRootCredentialResult
	method      string
	projectRoot string
}

func (r *rootScopedDeriveTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	r.method = req.Method
	var params daemonproto.WorkerDeriveRootCredentialParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		r.t.Fatalf("decode derive params: %v", err)
	}
	r.projectRoot = params.ProjectRoot
	raw, err := json.Marshal(r.result)
	if err != nil {
		r.t.Fatalf("marshal derive result: %v", err)
	}
	return &plugin.Response{
		Type:      plugin.TypeResponse,
		RequestID: req.RequestID,
		Result:    raw,
	}, nil
}

func (r *rootScopedDeriveTransport) Listen(context.Context) <-chan plugin.Message {
	return nil
}

func (r *rootScopedDeriveTransport) Close() error { return nil }

func newRootScopedDerivePluginManager(t *testing.T, transport plugin.Transport) *plugin.PluginManager {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name:      "trusted-cloud",
			Version:   "1.0.0",
			Transport: "stdio",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": &plugin.Component{Enabled: true},
			}),
		},
		Dir:    t.TempDir(),
		Source: plugin.SourceUser,
	}, transport)
	t.Cleanup(func() { _ = pm.Close() })
	return pm
}
