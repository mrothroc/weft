package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/workerscope"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

var (
	fakeCloudWorkerBuildOnce sync.Once
	fakeCloudWorkerBinary    string
	fakeCloudWorkerBuildErr  error
)

func TestWorkerCredential_WalkingSkeleton(t *testing.T) {
	c2URL := firstNonEmptyEnv("WEFT_E2E_C2_URL", "WEFT_C2_URL", "WEFT_API_URL")
	userToken := firstNonEmptyEnv("WEFT_E2E_AUTH_TOKEN", "WEFT_API_TOKEN", "WEFT_AUTH_TOKEN")
	tenantID := firstNonEmptyEnv("WEFT_E2E_TENANT_ID", "WEFT_TENANT_ID")
	if tenantID == "" && userToken != "" {
		tenantID = tenantIDFromJWT(userToken)
	}
	if c2URL == "" || userToken == "" || tenantID == "" {
		t.Skip("live C2 walking skeleton requires WEFT_E2E_C2_URL, WEFT_E2E_AUTH_TOKEN, and WEFT_E2E_TENANT_ID (or a tenant_id claim in the auth token)")
	}

	runWorkerCredentialWalkingSkeleton(t, c2URL, userToken, tenantID)
}

func TestWorkerCredential_WalkingSkeleton_LocalRecorder(t *testing.T) {
	c2stub := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	operatorToken := e2eutil.MakeE2EJWT(t, "cli-test@wefthq.com", time.Now().Add(time.Hour))
	tenantID := "tenant-local-e2e"

	result := runWorkerCredentialWalkingSkeleton(t, c2stub.URL, operatorToken, tenantID)
	t.Setenv("HOME", result.CredentialHome)
	t.Setenv("USERPROFILE", result.CredentialHome)
	pointer, err := workercred.ReadDefaultWorkerID()
	if err != nil {
		t.Fatal(err)
	}
	file, err := workercred.NewFileCredentialSource(result.Credential.WorkerID).Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRecordedWorkerIDs(os.Getenv(workerscope.ScopeEnv), result.Credential.WorkerID, file.WorkerID, pointer, result.Pull.WorkerID); err != nil {
		t.Fatal(err)
	}
	if file.GetScope() != tenantID {
		t.Fatalf("stored credential tenant = %q, want %q", file.GetScope(), tenantID)
	}
	if result.Pull.TenantID != tenantID {
		t.Fatalf("task pull X-Tenant-ID = %q, want %q", result.Pull.TenantID, tenantID)
	}
	if result.Pull.WorkerID != result.Credential.WorkerID {
		t.Fatalf("task pull X-Worker-ID = %q, want credential worker_id %q", result.Pull.WorkerID, result.Credential.WorkerID)
	}
	if result.Pull.Authorization != "Bearer "+result.Credential.AccessToken {
		t.Fatalf("task pull Authorization did not use the minted worker credential JWT")
	}
	if result.Pull.BFFToken != result.Credential.AccessToken {
		t.Fatalf("task pull X-BFF-Token did not use the minted worker credential")
	}
	if result.Pull.Authorization == "Bearer "+operatorToken {
		t.Fatalf("task pull Authorization used the operator token instead of the minted worker credential")
	}
	if strings.Count(result.Credential.AccessToken, ".") != 2 {
		t.Fatalf("minted access token is not JWT-shaped")
	}
	t.Logf("observed local C2 task-pull call: %s %s tenant_id=%s worker_id=%s jwt_auth=true", result.Pull.Method, result.Pull.Path, result.Pull.TenantID, result.Pull.WorkerID)
}

func checkRecordedWorkerIDs(scope, registration, file, pointer, pull string) error {
	if !workerscope.ValidScope(scope) {
		return fmt.Errorf("invalid TestMain worker scope %q", scope)
	}
	want := "weft-test-worker-" + scope
	for _, observation := range []struct{ name, id string }{
		{"registration", registration}, {"credential file", file}, {"default pointer", pointer}, {"task pull", pull},
	} {
		if observation.id != want {
			return fmt.Errorf("%s worker ID = %q, want %q", observation.name, observation.id, want)
		}
	}
	return nil
}

type workerCredentialWalkingSkeletonResult struct {
	CredentialHome string
	Credential     workercred.Credential
	Pull           c2TaskPullRequest
	DaemonStdout   string
	DaemonStderr   string
}

func runWorkerCredentialWalkingSkeleton(t *testing.T, c2URL, operatorToken, tenantID string) workerCredentialWalkingSkeletonResult {
	t.Helper()

	c2URL = normalizeC2BaseURL(c2URL)
	upstream, err := url.Parse(c2URL)
	if err != nil {
		t.Fatalf("parse C2 URL %q: %v", c2URL, err)
	}
	recorder := newC2RequestRecorder(t, upstream)

	root := t.TempDir()
	homeDir := t.TempDir()
	dbPath := filepath.Join(root, ".weft", "weft.db")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	writeCloudDaemonCapabilityPlugin(t, homeDir, buildFakeCloudWorkerBinary(t))
	writeFastWorkerDaemonConfig(t, root)

	registerStdout, registerStderr, err := e2eutil.RunCLIInDirWithEnv(t, dbPath, root, []string{
		"WEFT_API_URL=" + recorder.URL(),
		"WEFT_C2_URL=" + recorder.URL(),
		"WEFT_API_TOKEN=" + operatorToken,
		"WEFT_AUTH_TOKEN=" + operatorToken,
		"WEFT_WORKER_STDOUT=on",
		"HOME=" + homeDir,
		"USERPROFILE=" + homeDir,
	}, "worker", "register", "--tenant", tenantID)
	if err != nil {
		t.Fatalf("worker register failed: %v\nstdout:\n%s\nstderr:\n%s", err, registerStdout, registerStderr)
	}

	var credential workercred.Credential
	if err := json.Unmarshal(bytes.TrimSpace([]byte(registerStdout)), &credential); err != nil {
		t.Fatalf("worker register stdout is not credential JSON: %v\nstdout:\n%s\nstderr:\n%s", err, registerStdout, registerStderr)
	}
	if err := assertLiveWorkerCredential(credential, tenantID); err != nil {
		t.Fatalf("invalid worker credential from C2: %v", err)
	}
	credentialJSON, err := json.Marshal(credential)
	if err != nil {
		t.Fatalf("marshal worker credential: %v", err)
	}
	t.Logf("registered worker_id=%s tenant_id=%s access_token_jwt=%t", credential.WorkerID, credential.GetScope(), strings.Count(credential.AccessToken, ".") == 2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Registered before the cleanup below, so LIFO runs the stop first and the
	// worker no longer holds a retained workspace when it is removed.
	e2eutil.RemoveRetainedWorkspaces(t, dbPath)
	cmd := exec.CommandContext(ctx, e2eutil.HeadBinary(t, "credential worker"), "worker", "start", "--quiet")
	cmd.Dir = root
	cmd.Env = e2eutil.BuildTestEnv(root, dbPath,
		"WEFT_API_URL="+recorder.URL(),
		"WEFT_C2_URL="+recorder.URL(),
		"WEFT_API_TOKEN="+operatorToken,
		"WEFT_AUTH_TOKEN="+operatorToken,
		"WEFT_WORKER_CREDENTIAL="+string(credentialJSON),
		"HOME="+homeDir,
		"USERPROFILE="+homeDir,
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start daemon worker: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	waitConsumed := false
	defer func() {
		if waitConsumed {
			return
		}
		cancel()
		select {
		case <-done:
			waitConsumed = true
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			select {
			case <-done:
				waitConsumed = true
			case <-time.After(5 * time.Second):
			}
		}
	}()

	pull := recorder.waitForTaskPull(t, 20*time.Second)
	cancel()
	select {
	case err := <-done:
		waitConsumed = true
		if err != nil && !strings.Contains(err.Error(), "signal: killed") {
			t.Fatalf("daemon worker exited after task pull with error: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		waitConsumed = true
	}

	if pull.TenantID != tenantID {
		t.Fatalf("task pull X-Tenant-ID = %q, want %q", pull.TenantID, tenantID)
	}
	if pull.WorkerID == "" {
		t.Fatal("task pull missing X-Worker-ID")
	}
	if pull.WorkerID != credential.WorkerID {
		t.Fatalf("task pull X-Worker-ID = %q, want credential worker_id %q", pull.WorkerID, credential.WorkerID)
	}
	if pull.Authorization != "Bearer "+credential.AccessToken {
		t.Fatalf("task pull Authorization did not use the minted worker credential JWT")
	}
	if pull.BFFToken != credential.AccessToken {
		t.Fatalf("task pull X-BFF-Token did not use the minted worker credential")
	}
	if pull.Authorization == "Bearer "+operatorToken {
		t.Fatalf("task pull Authorization used the operator token instead of the minted worker credential")
	}
	if !daemonLogShowsWorkerCredentialPath(stderr.String()) {
		t.Fatalf("daemon log did not show worker credential path\nstderr:\n%s", stderr.String())
	}
	t.Logf("observed C2 task-pull call: %s %s tenant_id=%s worker_id=%s jwt_auth=true", pull.Method, pull.Path, pull.TenantID, pull.WorkerID)
	return workerCredentialWalkingSkeletonResult{
		CredentialHome: homeDir,
		Credential:     credential,
		Pull:           pull,
		DaemonStdout:   stdout.String(),
		DaemonStderr:   stderr.String(),
	}
}

type c2TaskPullRequest struct {
	Method        string
	Path          string
	Authorization string
	BFFToken      string
	TenantID      string
	WorkerID      string
}

type c2RequestRecorder struct {
	server *http.Server
	url    string

	mu        sync.Mutex
	taskPulls []c2TaskPullRequest
	notify    chan struct{}
}

func newC2RequestRecorder(t *testing.T, upstream *url.URL) *c2RequestRecorder {
	t.Helper()

	rec := &c2RequestRecorder{notify: make(chan struct{}, 1)}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
		},
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, fmt.Sprintf("proxy to real C2 failed: %v", err), http.StatusBadGateway)
	}

	srv := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/c2/tasks/next" {
			rec.mu.Lock()
			rec.taskPulls = append(rec.taskPulls, c2TaskPullRequest{
				Method:        r.Method,
				Path:          r.URL.Path,
				Authorization: r.Header.Get("Authorization"),
				BFFToken:      r.Header.Get("X-BFF-Token"),
				TenantID:      r.Header.Get("X-Tenant-ID"),
				WorkerID:      r.Header.Get("X-Worker-ID"),
			})
			rec.mu.Unlock()
			select {
			case rec.notify <- struct{}{}:
			default:
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	rec.server = srv.Config
	rec.url = srv.URL
	return rec
}

func (r *c2RequestRecorder) URL() string {
	return r.url
}

func (r *c2RequestRecorder) waitForTaskPull(t *testing.T, timeout time.Duration) c2TaskPullRequest {
	t.Helper()
	deadline := time.After(timeout)
	for {
		r.mu.Lock()
		if len(r.taskPulls) > 0 {
			pull := r.taskPulls[0]
			r.mu.Unlock()
			return pull
		}
		r.mu.Unlock()
		select {
		case <-r.notify:
		case <-deadline:
			t.Fatalf("timed out waiting for daemon to call real C2 /api/c2/tasks/next")
		}
	}
}

func daemonLogShowsWorkerCredentialPath(stderr string) bool {
	return strings.Contains(stderr, "worker credential loaded") ||
		strings.Contains(stderr, "cloud worker credential selected for daemon plugin") ||
		(strings.Contains(stderr, "worker backend initialized") &&
			strings.Contains(stderr, "mode=plugin-credential") &&
			strings.Contains(stderr, "credential_source=WEFT_WORKER_CREDENTIAL"))
}

func buildFakeCloudWorkerBinary(t *testing.T) string {
	t.Helper()
	fakeCloudWorkerBuildOnce.Do(func() {
		tmpDir, err := os.MkdirTemp("", "weft-fake-cloud-worker-*")
		if err != nil {
			fakeCloudWorkerBuildErr = err
			return
		}
		binName := "fake-cloud-worker"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		binPath := filepath.Join(tmpDir, binName)
		src := filepath.Join(e2eutil.FindRepoRoot(), "test", "e2e", "testdata", "fakecloudworker")
		cmd := exec.Command("go", "build", "-o", binPath, src)
		cmd.Dir = e2eutil.FindRepoRoot()
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		if err := cmd.Run(); err != nil {
			fakeCloudWorkerBuildErr = fmt.Errorf("go build fake cloud worker: %w\n%s", err, output.String())
			return
		}
		fakeCloudWorkerBinary = binPath
	})
	if fakeCloudWorkerBuildErr != nil {
		t.Fatalf("build fake cloud worker: %v", fakeCloudWorkerBuildErr)
	}
	if fakeCloudWorkerBinary == "" {
		t.Fatal("build fake cloud worker: empty binary path")
	}
	return fakeCloudWorkerBinary
}

func writeCloudDaemonCapabilityPlugin(t *testing.T, homeDir, binPath string) {
	t.Helper()
	pluginDir := filepath.Join(homeDir, ".weft", "plugins", "fake-cloud-worker")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	// The fake cloud plugin advertises the daemon:* capabilities the real cloud
	// manifest declares (worker-lifecycle + worker-fleet + worker-operator).
	// daemon:worker-operator (cloud trust) now drives BOTH the operator CLI
	// cluster visibility (internal/cli/cluster_gate.go) AND the cloud-worker
	// credential-backend selection (internal/cli/daemon_worker.go): a single
	// capability, so visibility and credential selection flip together. The legacy
	// worker:c2/worker:remote trust names were retired — daemon:worker-operator
	// alone must select the credential backend here.
	manifest := fmt.Sprintf(`name: fake-cloud-worker
version: 1.0.0
transport: stdio
binary: %s
consumes_credentials: true
components:
  daemon:
    enabled: true
    capabilities:
      - name: execution:process-drain-recovery-v1
        trust: cloud
        category: execution
      - name: daemon:worker-lifecycle
        trust: cloud
        category: worker
      - name: daemon:worker-fleet
        trust: cloud
        category: worker
      - name: daemon:worker-operator
        trust: cloud
        category: worker
`, binPath)
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

func writeFastWorkerDaemonConfig(t *testing.T, root string) {
	t.Helper()
	// Declare an executor because register and start both refuse an empty registry.
	config := `worker:
  poll_interval: 100ms
  backoff_max: 250ms
executors:
  - name: claude
    adapter: claude
    max_concurrent: 1
`
	if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte(config), 0o644); err != nil {
		t.Fatalf("write daemon config: %v", err)
	}
}

func assertLiveWorkerCredential(credential workercred.Credential, tenantID string) error {
	switch {
	case credential.AccessToken == "":
		return fmt.Errorf("missing access_token")
	case strings.Count(credential.AccessToken, ".") != 2:
		return fmt.Errorf("access_token is not a JWT")
	case credential.RefreshToken == "":
		return fmt.Errorf("missing refresh_token")
	case credential.WorkerID == "":
		return fmt.Errorf("missing worker_id")
	case credential.GetScope() != tenantID:
		return fmt.Errorf("tenant_id = %q, want %q", credential.GetScope(), tenantID)
	case !credential.AccessTokenExpiry.After(time.Now()):
		return fmt.Errorf("access_token_expiry is not in the future")
	default:
		return nil
	}
}

func firstNonEmptyEnv(names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return ""
}

func normalizeC2BaseURL(raw string) string {
	return strings.TrimSuffix(strings.TrimRight(raw, "/"), "/api/c2")
}

func tenantIDFromJWT(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	for _, key := range []string{"tenant_id", "tenantId", "tid"} {
		if value, ok := claims[key].(string); ok && value != "" {
			return value
		}
	}
	if firebase, ok := claims["firebase"].(map[string]any); ok {
		if value, ok := firebase["tenant"].(string); ok && value != "" {
			return value
		}
	}
	return ""
}
