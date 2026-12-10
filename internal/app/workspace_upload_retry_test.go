package app

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

// TestStdioWorkspaceUploadRetryClassification drives a real StdioTransport
// plugin fixture through the composition-root adapter and the host retry loop.
// It pins that a plugin ProtocolError's neutral code survives the stdio route
// error path even when the real provider omits the optional details object:
// workspace_too_large refuses, workspace_upload_transient retries with backoff,
// and workspace_upload_refresh retries immediately.
func TestStdioWorkspaceUploadRetryClassification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture requires a POSIX shell")
	}
	elapsed := map[string]time.Duration{}
	for _, tc := range []struct {
		name         string
		code         string
		withDetails  bool
		wantAttempts int
		tooLarge     bool
	}{
		{name: "too_large_with_details", code: "workspace_too_large", withDetails: true, wantAttempts: 1, tooLarge: true},
		{name: "too_large_without_details", code: "workspace_too_large", wantAttempts: 1, tooLarge: true},
		{name: "transient_with_details", code: "workspace_upload_transient", withDetails: true, wantAttempts: 3},
		{name: "transient_without_details", code: "workspace_upload_transient", wantAttempts: 3},
		{name: "refresh_with_details", code: "workspace_upload_refresh", withDetails: true, wantAttempts: 3},
		{name: "refresh_without_details", code: "workspace_upload_refresh", wantAttempts: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter, logPath := stdioWorkspaceUploadAdapter(t, tc.code, tc.withDetails)
			start := time.Now()
			_, err := dispatch.UploadWithRetry(t.Context(), adapter, "task", t.TempDir())
			elapsed[tc.name] = time.Since(start)
			if tc.tooLarge {
				if !errors.Is(err, dispatch.ErrWorkspaceTooLarge) {
					t.Fatalf("too-large upload error = %v, want ErrWorkspaceTooLarge", err)
				}
			} else if err == nil {
				t.Fatal("retryable upload unexpectedly succeeded")
			}
			if got := countUploadAttempts(t, logPath); got != tc.wantAttempts {
				t.Fatalf("upload attempts = %d, want %d", got, tc.wantAttempts)
			}
		})
	}
	for _, details := range []string{"with_details", "without_details"} {
		refresh, transient := elapsed["refresh_"+details], elapsed["transient_"+details]
		if refresh >= transient {
			t.Fatalf("%s: refresh retry elapsed %s is not less than transient backoff elapsed %s", details, refresh, transient)
		}
	}
}

func stdioWorkspaceUploadAdapter(t *testing.T, code string, withDetails bool) (*pluginUploaderAdapter, string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "attempts.log")
	script := filepath.Join(dir, "upload-fixture")
	details := ""
	if withDetails {
		details = `,\"details\":{}`
	}
	body := strings.Replace(uploadFixtureScript, "__DETAILS__", details, 1)
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	stdio := plugin.NewStdioTransportWithMode(script, "workspace-fixture", plugin.EnvModeEnforce)
	stdio.SetEnv("WEFT_TEST_UPLOAD_CODE", code)
	stdio.SetEnv("WEFT_TEST_UPLOAD_LOG", logPath)
	if err := stdio.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdio.Close() })
	stdio.StartReadLoop()
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	pm.InsertTestPlugin("workspace-fixture", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "workspace-fixture"}, Source: plugin.SourceUser},
		Transport:   stdio,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"workspace": true},
	})
	return &pluginUploaderAdapter{uploader: plugin.NewPluginWorkspaceUploader(plugin.NewComponentRouter(pm))}, logPath
}

// uploadFixtureScript is the real stdio fixture. The provider's error omits the
// optional details object when __DETAILS__ is replaced with the empty string,
// matching the real cloud provider's upload errors.
const uploadFixtureScript = `#!/bin/sh
while IFS= read -r request; do
  id=$(printf '%s' "$request" | sed 's/.*"request_id":"\([^"]*\)".*/\1/')
  printf '%s\n' "attempt" >> "$WEFT_TEST_UPLOAD_LOG"
  printf '%s\n' "{\"type\":\"response\",\"request_id\":\"$id\",\"error\":{\"code\":\"$WEFT_TEST_UPLOAD_CODE\",\"message\":\"private-key private-value\"__DETAILS__}}"
done
`

func countUploadAttempts(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		t.Fatal(err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
}
