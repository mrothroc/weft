package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestSecurityPolicyDefaults(t *testing.T) {
	p := DefaultSecurityPolicy()
	if p.AllowNetwork {
		t.Error("default policy should not allow network")
	}
	if p.MaxExecutionTime != 15*time.Minute {
		t.Errorf("MaxExecutionTime = %v, want %v", p.MaxExecutionTime, 15*time.Minute)
	}
	if len(p.EgressAllowlist) != 0 {
		t.Errorf("EgressAllowlist should be empty by default, got %v", p.EgressAllowlist)
	}
	if len(p.Credentials) != 0 {
		t.Errorf("Credentials should be empty by default, got %v", p.Credentials)
	}
}

func TestSecurityPolicyValidation(t *testing.T) {
	t.Run("valid policy", func(t *testing.T) {
		p := DefaultSecurityPolicy()
		if err := p.Validate(); err != nil {
			t.Errorf("Validate() error = %v", err)
		}
	})

	t.Run("zero max execution time is invalid", func(t *testing.T) {
		p := SecurityPolicy{MaxExecutionTime: 0}
		if err := p.Validate(); err == nil {
			t.Error("expected error for zero MaxExecutionTime")
		}
	})

	t.Run("negative max execution time is invalid", func(t *testing.T) {
		p := SecurityPolicy{MaxExecutionTime: -1 * time.Second}
		if err := p.Validate(); err == nil {
			t.Error("expected error for negative MaxExecutionTime")
		}
	})

	t.Run("network allowed requires egress allowlist", func(t *testing.T) {
		p := SecurityPolicy{
			AllowNetwork:     true,
			MaxExecutionTime: 5 * time.Minute,
			EgressAllowlist:  nil,
		}
		if err := p.Validate(); err == nil {
			t.Error("expected error when AllowNetwork=true but no EgressAllowlist")
		}
	})

	t.Run("network allowed with allowlist is valid", func(t *testing.T) {
		p := SecurityPolicy{
			AllowNetwork:     true,
			MaxExecutionTime: 5 * time.Minute,
			EgressAllowlist:  []string{"api.github.com"},
		}
		if err := p.Validate(); err != nil {
			t.Errorf("Validate() error = %v", err)
		}
	})
}

func TestCredentialEnvVars(t *testing.T) {
	creds := map[string]string{
		"API_KEY":    "secret-key-123",
		"API_SECRET": "secret-value-456",
	}
	p := SecurityPolicy{
		Credentials:      creds,
		MaxExecutionTime: 5 * time.Minute,
	}

	envVars, err := p.CredentialEnvVars()
	if err != nil {
		t.Fatalf("CredentialEnvVars: %v", err)
	}
	if len(envVars) != 2 {
		t.Fatalf("expected 2 env vars, got %d", len(envVars))
	}

	found := map[string]bool{}
	for _, ev := range envVars {
		parts := strings.SplitN(ev, "=", 2)
		if len(parts) != 2 {
			t.Errorf("malformed env var: %q", ev)
			continue
		}
		found[parts[0]] = true
		if parts[0] == "API_KEY" && parts[1] != "secret-key-123" {
			t.Errorf("API_KEY value = %q, want %q", parts[1], "secret-key-123")
		}
		if parts[0] == "API_SECRET" && parts[1] != "secret-value-456" {
			t.Errorf("API_SECRET value = %q, want %q", parts[1], "secret-value-456")
		}
	}
	if !found["API_KEY"] || !found["API_SECRET"] {
		t.Errorf("missing expected env vars, got %v", envVars)
	}
}

func TestCredentialEnvVarsEmpty(t *testing.T) {
	p := DefaultSecurityPolicy()
	envVars, err := p.CredentialEnvVars()
	if err != nil {
		t.Fatalf("CredentialEnvVars: %v", err)
	}
	if len(envVars) != 0 {
		t.Errorf("expected 0 env vars for empty credentials, got %d", len(envVars))
	}
}

func TestCredentialEnvVars_InvalidKeys(t *testing.T) {
	tests := []struct {
		name string
		key  string
	}{
		{"equals sign", "FOO=BAR"},
		{"space", "FOO BAR"},
		{"starts with digit", "1FOO"},
		{"hyphen", "FOO-BAR"},
		{"empty", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := SecurityPolicy{
				Credentials:      map[string]string{tt.key: "val"},
				MaxExecutionTime: 5 * time.Minute,
			}
			_, err := p.CredentialEnvVars()
			if err == nil {
				t.Errorf("expected error for key %q, got nil", tt.key)
			}
		})
	}
}

func TestVerifyTeardown(t *testing.T) {
	t.Run("passes when directory does not exist", func(t *testing.T) {
		if err := VerifyTeardown("/nonexistent/path/that/should/not/exist"); err != nil {
			t.Errorf("VerifyTeardown() error = %v", err)
		}
	})

	t.Run("fails when directory still exists", func(t *testing.T) {
		dir := t.TempDir()
		if err := VerifyTeardown(dir); err == nil {
			t.Error("expected error when directory still exists")
		}
	})

	t.Run("fails when directory has files", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "leftover.txt"), []byte("data"), 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyTeardown(dir); err == nil {
			t.Error("expected error when directory still exists with files")
		}
	})

	t.Run("fails for empty path", func(t *testing.T) {
		if err := VerifyTeardown(""); err == nil {
			t.Error("expected error for empty path")
		}
	})
}

func TestSecurityTeardownVerification(t *testing.T) {
	// Full lifecycle: provision workspace, add credentials, cleanup, verify teardown
	p := NewTmpdirProvisioner()
	ctx := t.Context()

	ws, err := p.Provision(ctx, ProvisionOpts{
		Mode:   ModeTmpdir,
		TaskID: "security-test-1",
	})
	if err != nil {
		t.Fatalf("Provision() error = %v", err)
	}

	// Simulate credential files being written (should not happen but we verify)
	credFile := filepath.Join(ws.RootDir, ".env")
	if err := os.WriteFile(credFile, []byte("API_KEY=secret-123"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	// Teardown verification should fail before cleanup
	if err := VerifyTeardown(ws.RootDir); err == nil {
		t.Error("VerifyTeardown should fail before cleanup")
	}

	// Credential check should fail before cleanup
	if err := VerifyNoCredentials(ws.RootDir, []string{"secret-123"}); err == nil {
		t.Error("VerifyNoCredentials should fail when credential value exists in files")
	}

	// Cleanup
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}

	// Teardown verification should pass after cleanup
	if err := VerifyTeardown(ws.RootDir); err != nil {
		t.Errorf("VerifyTeardown() error after cleanup = %v", err)
	}

	// Credential check should pass after cleanup (directory gone)
	if err := VerifyNoCredentials(ws.RootDir, []string{"secret-123"}); err != nil {
		t.Errorf("VerifyNoCredentials() error after cleanup = %v", err)
	}
}

func TestVerifyNoCredentials(t *testing.T) {
	t.Run("passes when directory does not exist", func(t *testing.T) {
		if err := VerifyNoCredentials("/nonexistent/path", []string{"secret"}); err != nil {
			t.Errorf("VerifyNoCredentials() error = %v", err)
		}
	})

	t.Run("passes when no credential values found", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.txt"), []byte("host=localhost"), 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyNoCredentials(dir, []string{"secret-value-xyz"}); err != nil {
			t.Errorf("VerifyNoCredentials() error = %v", err)
		}
	})

	t.Run("fails when credential value found in file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "leak.txt"), []byte("token=my-secret-token"), 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyNoCredentials(dir, []string{"my-secret-token"}); err == nil {
			t.Error("expected error when credential value is found in file")
		}
	})

	t.Run("fails when credential is preceded by a null byte", func(t *testing.T) {
		dir := t.TempDir()
		content := append([]byte{0}, []byte("token=my-secret-token")...)
		if err := os.WriteFile(filepath.Join(dir, "prefixed.txt"), content, 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyNoCredentials(dir, []string{"my-secret-token"}); err == nil {
			t.Error("expected error when credential is preceded by a null byte")
		}
	})

	t.Run("fails when credential value found in UTF-16 file", func(t *testing.T) {
		dir := t.TempDir()
		content := utf16LEWithBOM("token=my-secret-token")
		if err := os.WriteFile(filepath.Join(dir, "utf16.txt"), content, 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyNoCredentials(dir, []string{"my-secret-token"}); err == nil {
			t.Error("expected error when credential value is found in UTF-16 file")
		}
	})

	t.Run("fails when credential found in nested file", func(t *testing.T) {
		dir := t.TempDir()
		nested := filepath.Join(dir, "sub", "deep")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatalf("MkdirAll() error = %v", err)
		}
		if err := os.WriteFile(filepath.Join(nested, "config.json"), []byte(`{"key": "leaked-secret"}`), 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyNoCredentials(dir, []string{"leaked-secret"}); err == nil {
			t.Error("expected error when credential found in nested file")
		}
	})

	t.Run("skips legitimate binary files", func(t *testing.T) {
		dir := t.TempDir()
		binary := []byte{
			0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n',
			0x00, 0x00, 0x00, 0x0D, 'I', 'H', 'D', 'R',
			0x00, 0x00, 0x00, 0x01, 0xFF, 0xD8, 0x00, 0x00,
		}
		if err := os.WriteFile(filepath.Join(dir, "image.bin"), binary, 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyNoCredentials(dir, []string{"my-secret-token"}); err != nil {
			t.Errorf("VerifyNoCredentials() error = %v", err)
		}
	})

	t.Run("skips compiled object files by extension", func(t *testing.T) {
		dir := t.TempDir()
		object := []byte{
			0x7F, 'E', 'L', 'F',
			0x02, 0x01, 0x01, 0x00,
			0x00, 0x00, 0x00, 0x00,
			0x00, 0x00, 0x00, 0x00,
		}
		if err := os.WriteFile(filepath.Join(dir, "module.o"), object, 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := VerifyNoCredentials(dir, []string{"my-secret-token"}); err != nil {
			t.Errorf("VerifyNoCredentials() error = %v", err)
		}
	})

	t.Run("passes with empty credential list", func(t *testing.T) {
		dir := t.TempDir()
		if err := VerifyNoCredentials(dir, nil); err != nil {
			t.Errorf("VerifyNoCredentials() error = %v", err)
		}
	})

	t.Run("fails for empty path", func(t *testing.T) {
		if err := VerifyNoCredentials("", []string{"secret"}); err == nil {
			t.Error("expected error for empty path")
		}
	})
}

func utf16LEWithBOM(s string) []byte {
	encoded := utf16.Encode([]rune(s))
	buf := make([]byte, 0, 2+len(encoded)*2)
	buf = append(buf, 0xFF, 0xFE)
	for _, r := range encoded {
		buf = append(buf, byte(r), byte(r>>8))
	}
	return buf
}

func TestAuditTrail(t *testing.T) {
	t.Run("new trail is empty", func(t *testing.T) {
		trail := NewAuditTrail()
		if len(trail.Events) != 0 {
			t.Errorf("expected 0 events, got %d", len(trail.Events))
		}
	})

	t.Run("record adds events", func(t *testing.T) {
		trail := NewAuditTrail()
		trail.Record("worker-1", "task-1", ActionProvision, "workspace created")
		trail.Record("worker-1", "task-1", ActionExecute, "engine started")

		if len(trail.Events) != 2 {
			t.Fatalf("expected 2 events, got %d", len(trail.Events))
		}

		e := trail.Events[0]
		if e.WorkerID != "worker-1" {
			t.Errorf("WorkerID = %q, want %q", e.WorkerID, "worker-1")
		}
		if e.TaskID != "task-1" {
			t.Errorf("TaskID = %q, want %q", e.TaskID, "task-1")
		}
		if e.Action != ActionProvision {
			t.Errorf("Action = %q, want %q", e.Action, ActionProvision)
		}
		if e.Details != "workspace created" {
			t.Errorf("Details = %q, want %q", e.Details, "workspace created")
		}
		if e.Timestamp.IsZero() {
			t.Error("Timestamp should not be zero")
		}
	})

	t.Run("events are ordered by time", func(t *testing.T) {
		trail := NewAuditTrail()
		trail.Record("w1", "t1", ActionProvision, "first")
		trail.Record("w1", "t1", ActionExecute, "second")
		trail.Record("w1", "t1", ActionCleanup, "third")

		for i := 1; i < len(trail.Events); i++ {
			if trail.Events[i].Timestamp.Before(trail.Events[i-1].Timestamp) {
				t.Errorf("event %d timestamp before event %d", i, i-1)
			}
		}
	})

	t.Run("filter by task ID", func(t *testing.T) {
		trail := NewAuditTrail()
		trail.Record("w1", "task-a", ActionProvision, "a provision")
		trail.Record("w1", "task-b", ActionProvision, "b provision")
		trail.Record("w1", "task-a", ActionExecute, "a execute")

		filtered := trail.ForTask("task-a")
		if len(filtered) != 2 {
			t.Fatalf("expected 2 events for task-a, got %d", len(filtered))
		}
		for _, e := range filtered {
			if e.TaskID != "task-a" {
				t.Errorf("filtered event has TaskID = %q, want %q", e.TaskID, "task-a")
			}
		}
	})

	t.Run("filter by worker ID", func(t *testing.T) {
		trail := NewAuditTrail()
		trail.Record("w1", "t1", ActionProvision, "")
		trail.Record("w2", "t2", ActionProvision, "")
		trail.Record("w1", "t1", ActionCleanup, "")

		filtered := trail.ForWorker("w1")
		if len(filtered) != 2 {
			t.Fatalf("expected 2 events for w1, got %d", len(filtered))
		}
	})
}

func TestAuditTrailActions(t *testing.T) {
	// Verify all expected action constants are defined
	actions := []string{
		ActionProvision,
		ActionExecute,
		ActionGate,
		ActionCleanup,
		ActionCredentialInject,
	}
	for _, a := range actions {
		if a == "" {
			t.Errorf("action constant should not be empty")
		}
	}
}

func TestAuditTrailConcurrentSafe(t *testing.T) {
	trail := NewAuditTrail()
	done := make(chan struct{})

	// Write from multiple goroutines
	for i := 0; i < 10; i++ {
		go func(id int) {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 100; j++ {
				trail.Record("worker", "task", ActionExecute, "concurrent")
			}
		}(i)
	}

	for i := 0; i < 10; i++ {
		<-done
	}

	if len(trail.Events) != 1000 {
		t.Errorf("expected 1000 events, got %d", len(trail.Events))
	}
}

func TestEgressAllowlistContains(t *testing.T) {
	p := SecurityPolicy{
		EgressAllowlist:  []string{"api.github.com", "registry.npmjs.org"},
		AllowNetwork:     true,
		MaxExecutionTime: 5 * time.Minute,
	}

	if !p.EgressAllowed("api.github.com") {
		t.Error("expected api.github.com to be allowed")
	}
	if !p.EgressAllowed("registry.npmjs.org") {
		t.Error("expected registry.npmjs.org to be allowed")
	}
	if !p.EgressAllowed("api.github.com:443") {
		t.Error("expected api.github.com:443 to be allowed when host is allowlisted")
	}
	if p.EgressAllowed("evil.com") {
		t.Error("expected evil.com to be denied")
	}
}

func TestEgressAllowedWhenNetworkDisabled(t *testing.T) {
	p := SecurityPolicy{
		EgressAllowlist:  []string{"api.github.com"},
		AllowNetwork:     false,
		MaxExecutionTime: 5 * time.Minute,
	}
	if p.EgressAllowed("api.github.com") {
		t.Error("should deny all egress when network is disabled")
	}
}
