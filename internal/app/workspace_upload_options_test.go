package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type uploadOptionFixture struct {
	characterizationAppTransport
	result json.RawMessage
	calls  int
}

func (f *uploadOptionFixture) Send(_ context.Context, r *plugin.Request) (*plugin.Response, error) {
	f.calls++
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: r.RequestID, Result: f.result}, nil
}

func workspaceUploadAdapter(t *testing.T, raw string) (*pluginUploaderAdapter, *uploadOptionFixture) {
	t.Helper()
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	fixture := &uploadOptionFixture{result: json.RawMessage(raw)}
	pm.InsertTestPlugin("workspace-fixture", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "workspace-fixture"}, Source: plugin.SourceUser},
		Transport:   fixture,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"workspace": true},
	})
	return &pluginUploaderAdapter{uploader: plugin.NewPluginWorkspaceUploader(plugin.NewComponentRouter(pm))}, fixture
}

func TestReceiptServiceUploadOptionsInGuardedRequest(t *testing.T) {
	checkGuardedUploadContract(t, `,"provider_options":{"upload_setting":"  {\"enabled\":true}  ","empty":""}`,
		map[string]string{"caller_setting": "caller"}, map[string]string{"caller_setting": "caller", "upload_setting": `  {"enabled":true}  `, "empty": ""})
}

func TestReceiptServiceUploadWithoutOptionsKeepsContract(t *testing.T) {
	for _, tc := range []struct {
		name, fragment string
		caller         map[string]string
	}{
		{"omitted", "", nil},
		{"empty", `,"provider_options":{}`, nil},
		{"omitted_with_caller", "", map[string]string{"caller_setting": "caller"}},
		{"empty_with_caller", `,"provider_options":{}`, map[string]string{"caller_setting": "caller"}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkGuardedUploadContract(t, tc.fragment, tc.caller, tc.caller) })
	}
}

func checkGuardedUploadContract(t *testing.T, fragment string, caller, want map[string]string) {
	t.Helper()
	root := characterizationAppIsolation(t)
	provider, store := journalAppProvider(t, root)
	adapter, workspace := workspaceUploadAdapter(t, `{"object_path":"fixture://archive","sha256":"checksum"`+fragment+`}`)
	calls := 0
	var captured dispatch.EnqueueRequest
	var body json.RawMessage
	queue := mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodEnqueue {
			calls++
			params, err := daemonproto.DecodeGuardedEnqueueParams(raw)
			if err != nil {
				return nil, err
			}
			body = params.Request
			if err = json.Unmarshal(body, &captured); err != nil {
				return nil, err
			}
		}
		return invokePushFixture(ctx, provider, method, raw)
	}, func() []string { return []string{"engine"} })
	service := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, Enqueuer: queue, WorkspaceUploader: adapter})
	p, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", Target: "remote", ProviderOptions: caller}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	outcome, err := p.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(captured.Contract.ProviderOptions, want) || strings.Contains(string(body), "\"provider_options\"") != (len(want) > 0) {
		t.Fatalf("guarded enqueue provider options differ: got %d entries, want %d", len(captured.Contract.ProviderOptions), len(want))
	}
	if captured.Contract.WorkspaceURI != "fixture://archive" || captured.Contract.WorkspaceSHA256 != "checksum" || captured.Contract.WorkspaceMode != "tarball" || captured.Labels["project_root"] != root || captured.Run.RunID != outcome.RunID || captured.Run.Placement != "pool" {
		t.Fatal("guarded enqueue changed workspace or host identity")
	}
	var rows int
	if err := store.DB().QueryRow("SELECT count(*) FROM task_queue").Scan(&rows); err != nil || rows != 1 || calls != 1 || workspace.calls != 1 {
		t.Fatalf("queue rows=%d calls=%d uploads=%d error=%v", rows, calls, workspace.calls, err)
	}
}

func TestWorkspaceUploadRejectsInvalidOptionsThroughDispatch(t *testing.T) {
	for _, tc := range []struct{ name, raw, reason string }{
		{"oversize", "{" + strings.Repeat(" ", 64<<10) + "}", "size"},
		{"non_object", `["private-value"]`, "shape"},
		{"non_string", `{"private-key":null}`, "shape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			provider, _ := journalAppProvider(t, root)
			adapter, workspace := workspaceUploadAdapter(t, `{"object_path":"fixture://archive","sha256":"checksum","provider_options":`+tc.raw+`}`)
			calls := 0
			queue := mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodEnqueue {
					calls++
				}
				return invokePushFixture(ctx, provider, method, raw)
			}, func() []string { return []string{"engine"} })
			service := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, Enqueuer: queue, WorkspaceUploader: adapter})
			p, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", Target: "remote"}, dispatch.ConfigSnapshot{})
			if p != nil {
				p.FinalizeSession(t.Context())
			}
			var refusal *transport.ProtocolError
			if !errors.As(err, &refusal) || refusal.ErrorCode() != "INVALID_PARAMS" || refusal.ErrorKind() != "workspace_upload_options_invalid" || refusal.Details["reason"] != tc.reason {
				t.Fatalf("wanted typed %s refusal through dispatch, got %v", tc.reason, err)
			}
			if p != nil || calls != 0 || workspace.calls != 1 || strings.Contains(err.Error(), "private-") {
				t.Fatal("invalid result leaked, retried or reached queue preparation")
			}
		})
	}
}
