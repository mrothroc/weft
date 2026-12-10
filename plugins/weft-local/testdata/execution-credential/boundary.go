package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

// The optional test-owned mode file contains no credential value.
func serveBoundaryFixture() bool {
	project := filepath.Clean(os.Getenv("WEFT_PROJECT_ROOT"))
	if !filepath.IsAbs(project) {
		return false
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return false
	}
	file, err := root.Open("boundary-mode")
	if err != nil {
		_ = root.Close()
		return false
	}
	raw, readErr := io.ReadAll(file)
	_ = file.Close()
	_ = root.Close()
	if readErr != nil {
		return false
	}
	mode := strings.TrimSpace(string(raw))
	secret := os.Getenv(coreplugin.TaskTokenEnvKey)
	if secret == "" {
		secret = os.Getenv("WEFT_API_TOKEN")
	}
	if mode == "handshake" {
		recordBoundaryMethod(project, "handshake")
		if _, err := wire.NewReader(os.Stdin).ReadFrame(); err != nil {
			os.Exit(2)
		}
		if err := wire.NewWriter(os.Stdout).WriteFrame(wire.MessageEnvelope{Type: "unexpected-" + secret}); err != nil {
			os.Exit(2)
		}
		return true
	}
	if mode != "plain" {
		fmt.Fprintln(os.Stderr, "fixture stderr "+secret)
	}
	dispatcher := &boundaryDispatcher{mode: mode, secret: secret, project: project}
	if err := pluginserver.NewServer("credential-fixture", "1.0.0", []string{"storage", "tools", "meta"}, dispatcher).Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		os.Exit(2)
	}
	return true
}

// Only fixed public method names are recorded, never arbitrary request data.
func recordBoundaryMethod(project, marker string) {
	switch marker {
	case "handshake", "meta/workflow", "storage/ping", "tools/handle", "storage/" + coreplugin.ExecutionCredentialMethod:
	default:
		return
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		os.Exit(2)
	}
	file, err := root.OpenFile("boundary-methods", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		os.Exit(2)
	}
	_, writeErr := file.WriteString(marker + "\n")
	closeErr := file.Close()
	rootErr := root.Close()
	if writeErr != nil || closeErr != nil || rootErr != nil {
		os.Exit(2)
	}
}

type boundaryDispatcher struct{ mode, secret, project string }

func (d *boundaryDispatcher) HandleRequest(ctx context.Context, _, component, method string, _ json.RawMessage) (json.RawMessage, error) {
	recordBoundaryMethod(d.project, component+"/"+method)
	// Let the ordinary command reach its tool-error renderer. The readiness mode
	// separately exercises the real storage ping failure before command dispatch.
	if component == "storage" && method == "ping" && d.mode != "readiness" {
		return json.RawMessage(`{}`), nil
	}
	message := "plain control"
	if d.mode != "plain" {
		message = "fixture-refusal " + d.secret
		if progress := coreplugin.ProgressFromContext(ctx); progress != nil {
			progress("fixture progress " + d.secret)
		}
	}
	return nil, &coreplugin.ProtocolError{Code: "FORBIDDEN", Message: message, Details: map[string]any{"error_kind": "fixture_refusal", "nested": []any{message, map[string]any{"value": message}}}}
}
