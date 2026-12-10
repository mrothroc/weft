package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/plugin/transport"
)

type workspaceResultTransport struct {
	routerMockTransport
	raw string
}

func (m workspaceResultTransport) Send(_ context.Context, req *Request) (*Response, error) {
	return &Response{Type: TypeResponse, Result: json.RawMessage(m.raw), RequestID: req.RequestID}, nil
}

func uploadFixture(t *testing.T, raw string) (*daemonproto.WorkspaceUploadResult, error) {
	t.Helper()
	pm := NewPluginManager()
	pm.plugins["workspace-fixture"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "workspace-fixture"}, Source: "user"},
		Transport:   &workspaceResultTransport{raw: raw},
		State:       StateActive,
		ActiveComps: map[string]bool{"workspace": true},
	}
	return NewPluginWorkspaceUploader(NewComponentRouter(pm)).Upload(t.Context(), "task", t.TempDir())
}

func TestPluginWorkspaceUploadProviderOptionsValidation(t *testing.T) {
	const maxBytes = 64 << 10
	optionKeys := func(n int) string {
		m := make(map[string]string)
		for i := range n {
			m[fmt.Sprintf("item-%d", i)] = ""
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	response := func(options string) string {
		return `{"object_path":"fixture://archive","sha256":"checksum","other_field":true,"provider_options":` + options + `}`
	}
	for _, tc := range []struct{ name, raw, reason string }{
		{"omit", `{"object_path":"fixture://archive","sha256":"checksum"}`, ""},
		{"empty", response(`{}`), ""},
		{"raw_at_limit", response("{" + strings.Repeat(" ", maxBytes-2) + "}"), ""},
		{"raw_over_limit", response("{" + strings.Repeat(" ", maxBytes-1) + "}"), "size"},
		{"count_at_limit", response(optionKeys(64)), ""},
		{"count_over_limit", response(optionKeys(65)), "size"},
		{"key_at_limit", response(fmt.Sprintf(`{"%s":""}`, strings.Repeat("é", 64))), ""},
		{"key_over_limit", response(fmt.Sprintf(`{"%sa":""}`, strings.Repeat("é", 64))), "size"},
		{"empty_key", response(`{"":""}`), "shape"},
		{"value_at_limit", response(fmt.Sprintf(`{"a":"%s"}`, strings.Repeat("a", 1<<14))), ""},
		{"value_over_limit", response(fmt.Sprintf(`{"a":"%s"}`, strings.Repeat("a", (1<<14)+1))), "size"},
		{"encoded_over_limit", response(fmt.Sprintf(`{"a":"%s"}`, strings.Repeat("<", 1<<14))), "size"},
		{"array", response(`[]`), "shape"},
		{"null_object", response(`null`), "shape"},
		{"quoted_object", response(`"{}"`), "shape"},
		{"value_number", response(`{"private-key":42}`), "shape"},
		{"value_bool", response(`{"a":true}`), "shape"},
		{"value_null", response(`{"a":null}`), "shape"},
		{"value_object", response(`{"a":{"b":"private-value"}}`), "shape"},
		{"value_array", response(`{"a":["private-value"]}`), "shape"},
		{"folded_keys", response(`{"key":"private-value","KEY":""}`), "shape"},
		{"escaped_duplicate", response(`{"key":"","\u006bey":"private-value"}`), "shape"},
		{"field_alias", `{"Provider_Options":{"private-key":"private-value"}}`, "shape"},
		{"duplicate_field", `{"provider_options":{},"provider_options":{"secret":"private-value"}}`, "shape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := uploadFixture(t, tc.raw)
			if tc.reason == "" {
				if err != nil || result == nil || result.ArtifactURI != "fixture://archive" || result.SHA256 != "checksum" {
					t.Fatalf("valid upload did not preserve archive reference: %v", err)
				}
				return
			}
			var refusal *transport.ProtocolError
			if !errors.As(err, &refusal) || refusal.ErrorCode() != "INVALID_PARAMS" || refusal.ErrorKind() != "workspace_upload_options_invalid" || refusal.Details["reason"] != tc.reason {
				t.Fatalf("wanted typed %s refusal, got %v", tc.reason, err)
			}
			if result != nil || strings.Contains(err.Error(), "private-") {
				t.Fatal("refusal leaked result or diagnostic content")
			}
		})
	}
}

func TestWorkspaceUploadDiagnosticsOmitOptions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture requires a POSIX shell")
	}
	script := filepath.Join(t.TempDir(), "upload-fixture")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
IFS= read -r request
id=$(printf '%s' "$request" | sed 's/.*"request_id":"\([^"]*\)".*/\1/')
printf '%s\n' "{\"type\":\"progress\",\"request_id\":\"$id\",\"message\":\"private-key private-value\"}"
printf '%s\n' 'private-key private-value' >&2
printf '%s\n' "{\"type\":\"response\",\"request_id\":\"$id\",\"result\":{\"provider_options\":{\"private-key\":null}}}"
`), 0700); err != nil {
		t.Fatal(err)
	}
	logs := &privateDiagnosticSink{}
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(logger) })
	stdio := NewStdioTransportWithMode(script, "upload-fixture", EnvModeEnforce)
	if err := stdio.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdio.Close() })
	stdio.StartReadLoop()
	pm := NewPluginManager()
	pm.plugins["workspace-fixture"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "workspace-fixture"}, Source: "user"},
		Transport:   stdio,
		State:       StateActive,
		ActiveComps: map[string]bool{"workspace": true},
	}
	progress := &privateDiagnosticSink{}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = WithProgress(ctx, func(message string) { _, _ = progress.Write([]byte(message)) })
	_, err := NewPluginWorkspaceUploader(NewComponentRouter(pm)).Upload(ctx, "task", t.TempDir())
	for _, done := range []chan struct{}{stdio.stdoutDone, stdio.stderrDone} {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("workspace upload fixture failed to drain diagnostics")
		}
	}
	if strings.Contains(progress.String(), "private-") || strings.Contains(logs.String(), "private-") || strings.Contains(string(stdio.Stderr()), "private-") || (err != nil && strings.Contains(err.Error(), "private-")) {
		t.Fatal("workspace upload diagnostics exposed private option content")
	}
	if progress.String() != privateProgressNotice || err == nil {
		t.Fatal("missing generic progress or malformed upload refusal")
	}
}

// TestWorkspaceUploadRouteFailureClassifiesHostConditions pins the mapping from
// a host route error to its bounded reason. A plugin ProtocolError's code is
// trusted in full only with strictly validated wire evidence; a plugin-origin
// error without that evidence is trusted only for the three known upload codes.
func TestWorkspaceUploadRouteFailureClassifiesHostConditions(t *testing.T) {
	pluginOrigin := func(pe *ProtocolError) *ProtocolError {
		pe.MarkReceivedFromPlugin()
		return pe
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"no_active_provider", noActiveComponentProvider("workspace"), "provider_unavailable"},
		{"pinned_binding_refused", &bindingRefusedError{message: "component workspace binding changed"}, "route_refused"},
		{"host_transport_protocol_error", &ProtocolError{Code: "TIMEOUT", Message: "request timed out"}, "transport_failed"},
		{"host_protocol_error_known_code", &ProtocolError{Code: "workspace_upload_transient", Message: "private"}, "transport_failed"},
		{"plugin_origin_known_code_without_evidence", pluginOrigin(&ProtocolError{Code: "workspace_upload_transient", Message: "private"}), "workspace_upload_transient"},
		{"plugin_origin_unknown_code_without_evidence", pluginOrigin(&ProtocolError{Code: "provider_busy", Message: "private"}), ""},
		{"untyped_error", errors.New("injected upload"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := workspaceUploadRouteFailure(tc.err)
			var upload *WorkspaceUploadError
			if !errors.As(got, &upload) || upload.Code != tc.want {
				t.Fatalf("workspaceUploadRouteFailure(%v) = %v, want WorkspaceUploadError{Code:%q}", tc.err, got, tc.want)
			}
		})
	}
}
