package weftlocal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// The historical surface characterization now exposes the bundled default on both surfaces.
func TestCodeReviewCharacterization_BundledMCPAndCLIRegistered(t *testing.T) {
	manifest, err := plugin.ParseManifest(weftlocal.ManifestYAML)
	if err != nil {
		t.Fatal(err)
	}
	rootDir := t.TempDir()
	file := filepath.Join(rootDir, "review.txt")
	if err := os.WriteFile(file, []byte("Complete harmless text.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p := newCodeReviewPlugin(t, rootDir, nil)
	transport := &characterizationCodeTransport{plugin: p}
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: manifest, Source: plugin.SourceBundled, ReadFile: weftlocal.PluginFS.ReadFile,
	}, transport)
	if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
		t.Fatal(err)
	}
	var code app.ActiveBundleTool
	for _, tool := range app.SelectActiveBundleTools(pm) {
		if tool.Name == "code" {
			code = tool
		}
	}
	if code.Name != "code" || code.OwnerPlugin != "weft-local" || code.SourceRank != plugin.PluginSourceRank(plugin.SourceBundled) {
		t.Fatalf("bundled code selection = %+v", code)
	}
	reg := capability.New()
	for _, name := range manifest.EnabledComponents() {
		comp := manifest.Components.Get(name)
		for _, c := range comp.Capabilities {
			trust := capability.TrustLocal
			if c.Trust == "cloud" {
				trust = capability.TrustCloud
			}
			reg.Register(capability.Capability{Name: c.Name, Category: c.Category, Trust: trust, Source: manifest.Name, Label: c.Label})
		}
	}
	if !reg.Has("review:code") {
		t.Fatal("bundled manifest must advertise review:code")
	}
	mcp.InitCapabilityGatingManifest(manifest.Bundle.Metadata)
	for _, action := range []string{"code.review", "code.status"} {
		if got := mcp.CapabilityGatingManifest()[action].RequiredCapability; got != "review:code" {
			t.Fatalf("%s capability = %q", action, got)
		}
	}
	proxy := mcp.NewPluginProxyTool(code.Name, code.Description, code.Schema, code.Transport, code.Component, code.Timeout)
	if visible := mcp.ToolsForCapabilities([]mcp.Tool{proxy}, reg); len(visible) != 1 {
		t.Fatalf("MCP must expose the bundled default: %v", visible)
	}
	control := capability.New()
	control.Register(capability.Capability{Name: "review:code", Trust: capability.TrustLocal, Source: "control"})
	if len(mcp.ToolsForCapabilities([]mcp.Tool{proxy}, control)) != 1 {
		t.Fatal("MCP capability positive control failed")
	}
	newCLI := func() (*cobra.Command, *bytes.Buffer) {
		output := new(bytes.Buffer)
		root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
		root.SetOut(output)
		root.SetErr(output)
		if err := pluginproxy.Register(root, []app.ActiveBundleTool{code}); err != nil {
			t.Fatal(err)
		}
		return root, output
	}
	root, output := newCLI()
	review, _, err := root.Find([]string{"code", "review"})
	if err != nil || review.Name() != "review" {
		t.Fatalf("CLI review not registered: %v", err)
	}
	status, _, err := root.Find([]string{"code", "status"})
	if err != nil || status.Name() != "status" {
		t.Fatalf("CLI status not registered: %v", err)
	}
	for _, flag := range []string{"code-files", "guidance", "root"} {
		if review.Flags().Lookup(flag) == nil {
			t.Fatalf("missing CLI flag --%s", flag)
		}
	}
	if review.Flags().Lookup("release-id") == nil || review.Flags().Lookup("project-id") == nil {
		t.Fatal("CLI must accept release and project scope")
	}
	root.SetArgs([]string{"code", "review", "--help"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Deterministic local code review") {
		t.Fatalf("help lacks local attribution: %s", output)
	}
	if transport.calls != 0 {
		t.Fatal("help dispatched a request")
	}
	root, output = newCLI()
	root.SetArgs([]string{"code", "review", "--code-files", file, "--root", rootDir, "--guidance", "characterize local CLI"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	var response codeReviewResp
	if err := json.Unmarshal(output.Bytes(), &response); err != nil {
		t.Fatalf("decode CLI result: %v; %s", err, output)
	}
	if response.Source != "local" || response.Provider != "weft-local" || response.Mode != "local" || transport.calls != 1 {
		t.Fatalf("CLI attribution/call count: %+v, calls=%d", response, transport.calls)
	}
	root, _ = newCLI()
	root.SetArgs([]string{"code", "review", "--code-files", file, "--root", rootDir, "--guidance", "characterize scope", "--release-id", "release-characterization"})
	err = root.ExecuteContext(context.Background())
	if err == nil || !strings.Contains(err.Error(), "project_id and release_id must be supplied together") {
		t.Fatalf("scoped CLI refusal = %v", err)
	}
	if transport.calls != 2 {
		t.Fatal("scoped request did not reach the local pair validation")
	}
}

type characterizationCodeTransport struct {
	plugin *weftlocal.Plugin
	calls  int
}

func (tr *characterizationCodeTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	if req.Component != "tools" || req.Method != "handle" {
		return nil, fmt.Errorf("unexpected route: %s/%s", req.Component, req.Method)
	}
	var envelope struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &envelope); err != nil {
		return nil, err
	}
	if envelope.Tool != "code" {
		return nil, fmt.Errorf("unexpected tool %q", envelope.Tool)
	}
	tr.calls++
	result, err := tr.plugin.HandleRequest(ctx, envelope.Tool, envelope.Arguments)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Type: plugin.TypeResponse, Result: result, RequestID: req.RequestID}, nil
}
func (*characterizationCodeTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (*characterizationCodeTransport) Close() error { return nil }
