package pluginproxy

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// These tests pin the no-transport refusal for the two situations the single
// PROVIDER_UNAVAILABLE message currently conflates:
//
//   - bootstrap-only: the embedded manifest registered the tool at init() with
//     a nil transport and nothing live replaced it (no plugin is running);
//   - stale action route: a live owner registered the same tool with a wired
//     transport but its schema omits an action the bootstrap advertised, so
//     the bootstrap action subcommand keeps its nil transport.
//
// The first now reports that no plugin is running here; the second reports
// ACTION_NOT_SERVED naming the live provider and the actions it does serve.

// isolateRegistry swaps the package-global proxy tool routes for a fresh set
// so a classification test observes only the routes it registers, then
// restores the prior routes. Other tests may leave live transports registered
// on this package-global; without isolation a "no plugin is running" assertion
// would silently depend on test order.
func isolateRegistry(t *testing.T) {
	t.Helper()
	defaultRegistry.mu.Lock()
	savedTools := defaultRegistry.toolByName
	savedActions := defaultRegistry.toolByAction
	defaultRegistry.toolByName = make(map[string]app.ActiveBundleTool)
	defaultRegistry.toolByAction = make(map[string]map[string]registeredActionTool)
	defaultRegistry.mu.Unlock()
	t.Cleanup(func() {
		defaultRegistry.mu.Lock()
		defaultRegistry.toolByName = savedTools
		defaultRegistry.toolByAction = savedActions
		defaultRegistry.mu.Unlock()
	})
}

func classificationTool(name string, actions []string, transport plugin.Transport, identity plugin.ServingPluginIdentity) app.ActiveBundleTool {
	enum := make([]any, 0, len(actions))
	for _, action := range actions {
		enum = append(enum, action)
	}
	return app.ActiveBundleTool{
		Name:        name,
		Description: name + " fixture",
		Schema: map[string]any{
			"type":     "object",
			"required": []any{"action"},
			"properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": enum},
			},
		},
		Component:       "tools",
		Timeout:         time.Second,
		OwnerPlugin:     "provider-owner",
		ServingIdentity: identity,
		Transport:       transport,
	}
}

func TestNoTransport_BootstrapOnly(t *testing.T) {
	isolateRegistry(t)
	root := &cobra.Command{Use: "weft"}
	t.Cleanup(func() { Reset(root) })

	bootstrap := classificationTool("probe", []string{"status"}, nil, plugin.ServingPluginIdentity{})
	if err := Register(root, []app.ActiveBundleTool{bootstrap}); err != nil {
		t.Fatalf("Register bootstrap: %v", err)
	}

	_, stderr, err := executeCommand(t, root, "probe", "status")
	if err == nil {
		t.Fatal("expected dispatch failure")
	}
	got := decodeOODA(t, stderr)
	if got.Code != "PROVIDER_UNAVAILABLE" {
		t.Fatalf("code = %q, want PROVIDER_UNAVAILABLE", got.Code)
	}
	wantMessage := `plugin command "probe" unavailable: no plugin is running here`
	if got.Message != wantMessage {
		t.Fatalf("message = %q, want %q", got.Message, wantMessage)
	}
	wantNext := `run "weft init" to initialize a project; in an initialized project, check the plugin startup errors above`
	if got.Details["next_action"] != wantNext {
		t.Fatalf("next_action = %q, want %q", got.Details["next_action"], wantNext)
	}
}

// TestNoTransport_ActionOmittedByLiveOwner models the
// stale-route case: the bootstrap advertised list_work_logs, the live owner of
// probe serves only status, and the bootstrap action route remains. The
// dispatch must name the live provider and the unserved action instead of
// sending the operator to look for a broken plugin.
func TestNoTransport_ActionOmittedByLiveOwner(t *testing.T) {
	isolateRegistry(t)
	root := &cobra.Command{Use: "weft"}
	t.Cleanup(func() { Reset(root) })

	bootstrap := classificationTool("probe", []string{"status", "list_work_logs"}, nil, plugin.ServingPluginIdentity{})
	if err := Register(root, []app.ActiveBundleTool{bootstrap}); err != nil {
		t.Fatalf("Register bootstrap: %v", err)
	}
	live := classificationTool("probe", []string{"status"}, &fakeTransport{}, plugin.ServingPluginIdentity{
		ID:      "provider-id",
		Origin:  "project",
		Version: "1.2.3",
	})
	if err := Register(root, []app.ActiveBundleTool{live}); err != nil {
		t.Fatalf("Register live owner: %v", err)
	}

	// Precondition: the omitted action still resolves to the bootstrap route
	// with no transport while the bare route carries the live transport.
	if got := lookupActionTool("probe", "list_work_logs"); got.Transport != nil {
		t.Fatalf("expected stale bootstrap action route, got %+v", got)
	}
	if got := lookupTool("probe"); got.Transport == nil {
		t.Fatal("expected live bare route with transport")
	}

	_, stderr, err := executeCommand(t, root, "probe", "list_work_logs")
	if err == nil {
		t.Fatal("expected dispatch failure")
	}
	got := decodeOODA(t, stderr)
	if got.Code != "ACTION_NOT_SERVED" {
		t.Fatalf("code = %q, want ACTION_NOT_SERVED", got.Code)
	}
	wantMessage := `probe action "list_work_logs" is not served by the active provider "provider-id" (project 1.2.3)`
	if got.Message != wantMessage {
		t.Fatalf("message = %q, want %q", got.Message, wantMessage)
	}
	wantNext := `run "weft probe --help" to list the actions provider-id serves: status`
	if got.Details["next_action"] != wantNext {
		t.Fatalf("next_action = %q, want %q", got.Details["next_action"], wantNext)
	}

	// The refusal is attributed to the live owner, not the stale bootstrap
	// entry's (empty) identity.
	var identity struct {
		Meta struct {
			Serving plugin.ServingPluginIdentity `json:"serving_plugin"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal([]byte(stderr), &identity); err != nil {
		t.Fatalf("unmarshal serving identity: %v", err)
	}
	if identity.Meta.Serving.ID != "provider-id" || identity.Meta.Serving.Origin != "project" || identity.Meta.Serving.Version != "1.2.3" {
		t.Fatalf("serving identity = %+v", identity.Meta.Serving)
	}
}

// TestNoTransport_HostShimLiveOwner covers a tool whose live owner is reached
// only through action routes, as host-shim tools are: the bare route stays the
// bootstrap entry, yet the refusal must still find and name the live provider,
// and a live action route alone means a plugin is running.
func TestNoTransport_HostShimLiveOwner(t *testing.T) {
	isolateRegistry(t)
	bootstrap := classificationTool("probe", []string{"status", "list_work_logs"}, nil, plugin.ServingPluginIdentity{})
	live := classificationTool("probe", []string{"status"}, &fakeTransport{}, plugin.ServingPluginIdentity{ID: "provider-id", Origin: "project", Version: "1.2.3"})
	defaultRegistry.mu.Lock()
	defaultRegistry.toolByName["probe"] = bootstrap
	defaultRegistry.toolByAction["probe"] = map[string]registeredActionTool{
		"status":         {tool: live},
		"list_work_logs": {tool: bootstrap},
	}
	defaultRegistry.mu.Unlock()

	if !hasLiveRoute() {
		t.Fatal("a live action route must count as a running plugin")
	}
	var stderr strings.Builder
	err := dispatchRendered(context.Background(), bootstrap, map[string]any{"action": "list_work_logs"}, io.Discard, &stderr, outputPassthrough)
	if err == nil {
		t.Fatal("expected dispatch failure")
	}
	got := decodeOODA(t, stderr.String())
	if got.Code != "ACTION_NOT_SERVED" {
		t.Fatalf("code = %q, want ACTION_NOT_SERVED (message %q)", got.Code, got.Message)
	}
	if want := `probe action "list_work_logs" is not served by the active provider "provider-id" (project 1.2.3)`; got.Message != want {
		t.Fatalf("message = %q, want %q", got.Message, want)
	}
}
