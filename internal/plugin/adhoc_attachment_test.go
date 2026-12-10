package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocReferenceIssuerAttachmentLostAckReplaysSameControl(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	authority, err := adhoclease.Open(t.Context(), adhoclease.Config{Path: path, Layout: layout, IssuerDirectory: filepath.Join(t.TempDir(), "issuer")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := authority.Close(); err != nil {
			t.Error(err)
		}
	})
	pm := NewPluginManager()
	owner := reconcileTestPlugin("provider", SourceProject, map[string]*Component{"daemon": {Enabled: true}})
	owner.Transport = NewStdioTransportWithMode("/not/started", "provider", EnvModeEnforce)
	pm.plugins["provider"] = owner
	if err := ApplyAdhocReferenceEnvironment(t.Context(), pm, root); err != nil {
		t.Fatal(err)
	}
	owner.State = StateActive
	owner.ActiveComps["daemon"] = true
	scope := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "partition", StoreID: "store", ProviderPartition: "local", SourceRoot: root}
	contract := daemonproto.NewAdhocContractResult(scope, strings.Repeat("A", 43))
	state := daemonproto.NewAdhocIssuerAttachments(owner.adhocLaunch.bootstrap, contract.ProviderIncarnation, scope)
	var attempts []string
	lost := errors.New("attachment reply lost after install")
	call := NewComponentRouter(pm).AdhocAuthorityCall(authority, root, func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		switch method {
		case daemonproto.MethodTaskAdhocContract:
			return json.Marshal(contract)
		case daemonproto.MethodTaskAdhocAttach:
			request, err := daemonproto.DecodeAdhocIssuerAttachment(raw)
			if err != nil {
				return nil, err
			}
			ack, err := state.Attach(request)
			if err != nil {
				return nil, err
			}
			attempts = append(attempts, string(raw))
			if len(attempts) == 1 {
				return nil, lost
			}
			return json.Marshal(ack)
		default:
			return json.RawMessage(`{}`), nil
		}
	})
	params, err := json.Marshal(daemonproto.AdhocScopeParams{Version: 2, TaskRef: "subject", ExpectedScope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = call(t.Context(), daemonproto.MethodTaskAdhocScope, params); !errors.Is(err, lost) {
		t.Fatalf("lost ack hidden: %v", err)
	}
	if _, err = call(t.Context(), daemonproto.MethodTaskAdhocScope, params); err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 2 || attempts[0] != attempts[1] {
		t.Fatal("lost attachment ack minted a different control instead of exact replay")
	}

	contract.ProviderIncarnation = "B" + strings.Repeat("A", 42)
	state = daemonproto.NewAdhocIssuerAttachments(owner.adhocLaunch.bootstrap, contract.ProviderIncarnation, scope)
	if _, err = call(t.Context(), daemonproto.MethodTaskAdhocScope, params); err != nil {
		t.Fatal("new child could not receive fresh attachment:", err)
	}
	if len(attempts) != 3 || attempts[2] == attempts[1] {
		t.Fatal("provider restart reused stale control")
	}
}

func TestAdhocReferenceArtifactHookContractRoute(t *testing.T) {
	pm := NewPluginManager()
	owner := reconcileTestPlugin("provider", SourceProject, map[string]*Component{"daemon": {Enabled: true}})
	owner.Transport = NewStdioTransportWithMode("/not/started", "provider", EnvModeEnforce)
	pm.plugins["provider"] = owner
	if err := ApplyAdhocReferenceEnvironment(t.Context(), pm, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	owner.State = StateActive
	owner.ActiveComps["daemon"] = true
	calls := 0
	adapter := &taskcoord.Adapter{Call: NewComponentRouter(pm).AdhocAuthorityCall(nil, "", func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		calls++
		if method != daemonproto.MethodArtifactHookContract {
			t.Fatalf("unexpected provider call before artifact contract: %s", method)
		}
		return json.Marshal(daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"fixture_hook"}})
	})}
	hooks := taskcoord.ArtifactHooks{Adapter: adapter, Declared: func(context.Context) error { return nil }}
	// This is the runner's actual preflight route. It needs no issued effect or
	// issuer attachment; publication still uses the signed task effect path.
	if err := hooks.Contract(t.Context()); err != nil {
		t.Fatalf("read-only artifact contract classified as signed effect: %v", err)
	}
	if calls != 1 {
		t.Fatalf("contract calls=%d; want exactly one metadata call", calls)
	}
	for _, method := range []string{daemonproto.MethodTaskAdhocApply, daemonproto.MethodTaskAdhocCancel, "unrecognized"} {
		_, err := adapter.Route(t.Context(), method, json.RawMessage(`{}`))
		var protocol *transport.ProtocolError
		if !errors.As(err, &protocol) || protocol.ErrorKind() != "adhoc_reference_invalid" {
			t.Errorf("unsigned %s was not refused: %v", method, err)
		}
	}
	if calls != 1 {
		t.Fatal("invalid effect reached provider through metadata exception")
	}
}
