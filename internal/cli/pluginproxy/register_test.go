package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

func TestRegister_NoPlugins(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	if err := Register(root, nil); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got := len(root.Commands()); got != 0 {
		t.Fatalf("commands = %d, want 0", got)
	}
}

func TestRegister_BuildsActionSubcommands(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	if err := Register(root, []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	probe := childByName(root, "probe")
	if probe == nil {
		t.Fatal("missing probe command")
	}
	for _, name := range []string{"status", "echo"} {
		if childByName(probe, name) == nil {
			t.Fatalf("missing action subcommand %q", name)
		}
	}
}

func TestRegister_BareCommandWhenNoActionEnum(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	if err := Register(root, []app.ActiveBundleTool{testTool(bareSchema(), &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	probe := childByName(root, "probe")
	if probe == nil {
		t.Fatal("missing probe command")
	}
	if got := len(probe.Commands()); got != 0 {
		t.Fatalf("subcommands = %d, want 0", got)
	}
}

func TestRegister_MarksSchemaRequiredFlags(t *testing.T) {
	schema := actionSchema()
	schema["required"] = []any{"action", "message"}
	root := &cobra.Command{Use: "weft"}
	if err := Register(root, []app.ActiveBundleTool{testTool(schema, &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	probe := childByName(root, "probe")
	if probe == nil {
		t.Fatal("missing probe command")
	}
	echo := childByName(probe, "echo")
	if echo == nil {
		t.Fatal("missing echo subcommand")
	}
	flag := echo.Flags().Lookup("message")
	if flag == nil {
		t.Fatal("missing message flag")
	}
	if !strings.Contains(flag.Usage, "(required)") {
		t.Fatalf("message required help marker missing: %q", flag.Usage)
	}
	if flag := echo.Flags().Lookup("action"); flag != nil {
		t.Fatalf("action should not be exposed as a flag")
	}
	if flag := echo.Flags().Lookup("missing"); flag != nil {
		t.Fatalf("missing schema property should not create a flag")
	}
}

func TestRegister_DispatchCommandsSilenceErrors(t *testing.T) {
	bare := buildToolCommand(testTool(bareSchema(), &fakeTransport{}))
	if !bare.SilenceErrors {
		t.Fatal("bare dispatch command should silence cobra errors")
	}

	parent := buildToolCommand(testTool(actionSchema(), &fakeTransport{}))
	if parent.SilenceErrors {
		t.Fatal("non-dispatch action parent should not silence cobra errors")
	}
	echo := childByName(parent, "echo")
	if echo == nil {
		t.Fatal("missing echo subcommand")
	}
	if !echo.SilenceErrors {
		t.Fatal("action dispatch subcommand should silence cobra errors")
	}
}

// TestRegister_MergesIntoExistingParent locks in the enhancement where when a
// top-level command of the same name as a plugin tool already exists, the proxy
// merges its action subcommands into the existing parent instead of skipping the
// whole tool.
func TestRegister_MergesIntoExistingParent(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	hostShim := &cobra.Command{Use: "probe"}
	hostStaticSub := &cobra.Command{Use: "watch"}
	hostShim.AddCommand(hostStaticSub)
	root.AddCommand(hostShim)

	if err := Register(root, []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got := len(root.Commands()); got != 1 {
		t.Fatalf("top-level commands = %d, want 1 (only the host shim)", got)
	}
	if root.Commands()[0] != hostShim {
		t.Fatal("host shim was replaced; must merge into it")
	}
	// Host static subcommand must survive.
	if childByName(hostShim, "watch") == nil {
		t.Fatal("host static subcommand `watch` was removed by merge")
	}
	// Proxy action subcommands must be merged in.
	for _, name := range []string{"status", "echo"} {
		if childByName(hostShim, name) == nil {
			t.Fatalf("plugin action subcommand %q not merged into host shim", name)
		}
	}
}

// TestRegister_PerActionCollisionPreservesHostSubcommand verifies that
// when a plugin action name collides with an existing static subcommand
// under the host shim, the host's subcommand keeps ownership and the
// proxy skips that specific action (other actions still merge).
func TestRegister_PerActionCollisionPreservesHostSubcommand(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	hostShim := &cobra.Command{Use: "probe"}
	// Pre-claim the `status` action name with a host-owned subcommand.
	hostOwnedStatus := &cobra.Command{Use: "status", Short: "host-owned status"}
	hostShim.AddCommand(hostOwnedStatus)
	root.AddCommand(hostShim)

	if err := Register(root, []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	got := childByName(hostShim, "status")
	if got == nil {
		t.Fatal("host-owned status subcommand was removed")
	}
	if got != hostOwnedStatus {
		t.Fatal("host-owned status was replaced by proxy-built command")
	}
	// `echo` should still be merged in since it does not collide.
	if childByName(hostShim, "echo") == nil {
		t.Fatal("non-colliding plugin action `echo` was not merged")
	}
}

func TestRegister_AttachesStaticSubcommandToProxyBuiltParent(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	staticSub := &cobra.Command{Use: "inspect"}
	RegisterStaticSubcommand("static-built-parent", staticSub)
	tool := testToolWithNameAndActions("static-built-parent", "owner", 1, []string{"status"}, &fakeTransport{})

	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatalf("Register second: %v", err)
	}

	parent := childByName(root, "static-built-parent")
	if parent == nil {
		t.Fatal("missing proxy-built parent")
	}
	if childByName(parent, "inspect") != staticSub {
		t.Fatal("static subcommand was not attached to proxy-built parent")
	}
	if got := countChildrenNamed(parent, "inspect"); got != 1 {
		t.Fatalf("static subcommand count = %d, want 1", got)
	}
	if childByName(parent, "status") == nil {
		t.Fatal("plugin action subcommand was not merged")
	}
}

func TestRegister_StaticSubcommandWinsActionCollision(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	transport := &fakeTransport{}
	ranStatic := false
	staticStatus := &cobra.Command{
		Use: "status",
		RunE: func(cmd *cobra.Command, args []string) error {
			ranStatic = true
			return nil
		},
	}
	RegisterStaticSubcommand("static-action-collision", staticStatus)
	tool := testToolWithNameAndActions("static-action-collision", "owner", 1, []string{"status", "echo"}, transport)

	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	parent := childByName(root, "static-action-collision")
	if parent == nil {
		t.Fatal("missing proxy-built parent")
	}
	if childByName(parent, "status") != staticStatus {
		t.Fatal("static status subcommand was replaced")
	}
	if childByName(parent, "echo") == nil {
		t.Fatal("non-colliding plugin action was not merged")
	}
	if _, stderr, err := executeCommand(t, root, "static-action-collision", "status"); err != nil {
		t.Fatalf("execute static status: %v\nstderr=%s", err, stderr)
	}
	if !ranStatic {
		t.Fatal("static status subcommand did not run")
	}
	if transport.lastReq != nil {
		t.Fatal("plugin transport received dispatch for static-owned action")
	}
}

func TestRegister_AttachesStaticSubcommandToExistingParent(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	hostShim := &cobra.Command{Use: "static-existing-parent"}
	root.AddCommand(hostShim)
	staticSub := &cobra.Command{Use: "inspect"}
	RegisterStaticSubcommand("static-existing-parent", staticSub)
	tool := testToolWithNameAndActions("static-existing-parent", "owner", 1, []string{"status"}, &fakeTransport{})

	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(hostShim, "inspect") != staticSub {
		t.Fatal("static subcommand was not attached to existing parent")
	}
	if childByName(hostShim, "status") == nil {
		t.Fatal("plugin action subcommand was not merged")
	}
}

func TestRegister_MultiplePluginsMergeDistinctActionsUnderSameTool(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	low := testToolWithActions("embedded-owner", 1, []string{"status"}, &fakeTransport{})
	high := testToolWithActions("project-owner", 3, []string{"echo"}, &fakeTransport{})

	if err := Register(root, []app.ActiveBundleTool{low, high}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got := len(root.Commands()); got != 1 {
		t.Fatalf("top-level commands = %d, want 1", got)
	}
	probe := childByName(root, "probe")
	if probe == nil {
		t.Fatal("missing probe command")
	}
	for _, name := range []string{"status", "echo"} {
		if childByName(probe, name) == nil {
			t.Fatalf("missing merged action subcommand %q", name)
		}
	}
}

func TestRegister_MultiplePluginsPerActionRankPrecedence(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	lowTransport := &fakeTransport{}
	highTransport := &fakeTransport{}
	low := testToolWithActions("embedded-owner", 1, []string{"status"}, lowTransport)
	high := testToolWithActions("project-owner", 3, []string{"status"}, highTransport)

	if err := Register(root, []app.ActiveBundleTool{low, high}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, stderr, err := executeCommand(t, root, "probe", "status"); err != nil {
		t.Fatalf("execute status: %v\nstderr=%s", err, stderr)
	}
	if highTransport.lastReq == nil {
		t.Fatal("higher-rank transport did not receive dispatch")
	}
	if lowTransport.lastReq != nil {
		t.Fatal("lower-rank transport received dispatch")
	}
}

func TestRegister_MultiplePluginsToolNameRankTieDropsWholeName(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(previous)
	})

	a := testToolWithActions("user-owner-a", 2, []string{"status"}, &fakeTransport{})
	b := testToolWithActions("user-owner-b", 2, []string{"status"}, &fakeTransport{})
	if err := Register(root, []app.ActiveBundleTool{a, b}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if childByName(root, "probe") != nil {
		t.Fatal("same-rank tool-name conflict should drop the whole command")
	}
	logText := logs.String()
	if !strings.Contains(logText, "level=ERROR") ||
		!strings.Contains(logText, "same-rank tool-name conflict; both entries dropped") {
		t.Fatalf("missing same-rank conflict error log; logs=%s", logText)
	}
}

func TestRegister_MultiPluginDispatchRoutesToDeclaringTransport(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	statusTransport := &fakeTransport{}
	echoTransport := &fakeTransport{}
	statusTool := testToolWithActions("status-owner", 3, []string{"status"}, statusTransport)
	echoTool := testToolWithActions("echo-owner", 2, []string{"echo"}, echoTransport)

	if err := Register(root, []app.ActiveBundleTool{statusTool, echoTool}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, stderr, err := executeCommand(t, root, "probe", "status"); err != nil {
		t.Fatalf("execute status: %v\nstderr=%s", err, stderr)
	}
	if statusTransport.lastReq == nil {
		t.Fatal("status transport did not receive status dispatch")
	}
	if echoTransport.lastReq != nil {
		t.Fatal("echo transport received status dispatch")
	}

	statusTransport.lastReq = nil
	echoTransport.lastReq = nil
	if _, stderr, err := executeCommand(t, root, "probe", "echo"); err != nil {
		t.Fatalf("execute echo: %v\nstderr=%s", err, stderr)
	}
	if echoTransport.lastReq == nil {
		t.Fatal("echo transport did not receive echo dispatch")
	}
	if statusTransport.lastReq != nil {
		t.Fatal("status transport received echo dispatch")
	}
}

func TestRegister_Idempotent(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	sel := []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}
	if err := Register(root, sel); err != nil {
		t.Fatalf("Register first: %v", err)
	}
	if err := Register(root, sel); err != nil {
		t.Fatalf("Register second: %v", err)
	}
	if got := len(root.Commands()); got != 1 {
		t.Fatalf("commands = %d, want 1", got)
	}
}

func TestRegister_ResetClearsDynamic(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	if err := Register(root, []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	Reset(root)
	if got := len(root.Commands()); got != 0 {
		t.Fatalf("commands = %d, want 0", got)
	}
}

// TestRegister_ResetPreservesHostShim verifies that Reset detaches only the
// proxy-added action subcommands from a host shim — the host shim itself
// and its static subcommands survive.
func TestRegister_ResetPreservesHostShim(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	hostShim := &cobra.Command{Use: "probe"}
	hostStaticSub := &cobra.Command{Use: "watch"}
	hostShim.AddCommand(hostStaticSub)
	root.AddCommand(hostShim)

	if err := Register(root, []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	Reset(root)
	if childByName(root, "probe") != hostShim {
		t.Fatal("host shim was removed by Reset")
	}
	if childByName(hostShim, "watch") != hostStaticSub {
		t.Fatal("host static subcommand was removed by Reset")
	}
	for _, name := range []string{"status", "echo"} {
		if childByName(hostShim, name) != nil {
			t.Fatalf("proxy-added action %q was not detached by Reset", name)
		}
	}
}

// TestRegister_ResetPreservesHostShim_AllActionsCollide locks in the
// CRITICAL fix for the case where every plugin action collides with an
// existing static subcommand (merged count = 0). Reset() must still treat
// the parent as a host shim and leave it attached to root.
func TestRegister_ResetPreservesHostShim_AllActionsCollide(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	hostShim := &cobra.Command{Use: "probe"}
	// Pre-claim every plugin action name with host-owned subcommands.
	for _, name := range []string{"status", "echo"} {
		hostShim.AddCommand(&cobra.Command{Use: name})
	}
	root.AddCommand(hostShim)

	if err := Register(root, []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	Reset(root)
	if childByName(root, "probe") != hostShim {
		t.Fatal("host shim was removed by Reset even though no actions merged into it")
	}
	for _, name := range []string{"status", "echo"} {
		if childByName(hostShim, name) == nil {
			t.Fatalf("host-owned static subcommand %q was removed", name)
		}
	}
}

// TestRegister_PositionalIDNotMarkedRequired covers the CRITICAL fix for
// the MarkFlagRequired-blocks-positional bug. The schema marks `id` as
// required; cobra would normally reject `<positional>` invocations
// without --id. The proxy now skips marking `--id` required precisely
// because it is the positional-bind target.
func TestRegister_PositionalIDNotMarkedRequired(t *testing.T) {
	schema := map[string]any{
		"type":     "object",
		"required": []any{"action", "id"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"get"}},
			"id":     map[string]any{"type": "string", "description": "Entity ID"},
			"status": map[string]any{"type": "string", "description": "Status filter"},
		},
	}
	root := &cobra.Command{Use: "weft"}
	if err := Register(root, []app.ActiveBundleTool{{
		Name:        "probe",
		Description: "Probe command",
		Schema:      schema,
		Component:   "tools",
		Transport: &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
			var envelope struct {
				Tool      string         `json:"tool"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &envelope); err != nil {
				return nil, err
			}
			raw, _ := json.Marshal(envelope.Arguments)
			return &plugin.Response{Type: plugin.TypeResponse, Result: raw, RequestID: req.RequestID}, nil
		}},
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	stdout, stderr, err := executeCommand(t, root, "probe", "get", "the-id-value")
	if err != nil {
		t.Fatalf("execute with positional id: %v\nstderr=%s", err, stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("unmarshal stdout: %v\n%s", err, stdout)
	}
	if got["id"] != "the-id-value" {
		t.Fatalf("positional arg not bound to id; got = %#v", got)
	}
}

func childByName(parent *cobra.Command, name string) *cobra.Command {
	for _, child := range parent.Commands() {
		if child.Name() == name {
			return child
		}
	}
	return nil
}

func countChildrenNamed(parent *cobra.Command, name string) int {
	var count int
	for _, child := range parent.Commands() {
		if child.Name() == name {
			count++
		}
	}
	return count
}

func testToolWithActions(owner string, rank int, actions []string, transport plugin.Transport) app.ActiveBundleTool {
	bt := testTool(actionSchemaWithActions(actions...), transport)
	bt.OwnerPlugin = owner
	bt.SourceRank = rank
	return bt
}

func testToolWithNameAndActions(name, owner string, rank int, actions []string, transport plugin.Transport) app.ActiveBundleTool {
	bt := testToolWithActions(owner, rank, actions, transport)
	bt.Name = name
	return bt
}

func actionSchemaWithActions(actions ...string) map[string]any {
	enum := make([]any, 0, len(actions))
	for _, action := range actions {
		enum = append(enum, action)
	}
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action":  map[string]any{"type": "string", "enum": enum},
			"message": map[string]any{"type": "string", "description": "Message to send"},
		},
	}
}
