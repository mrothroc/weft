package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/transport"
)

func TestProtocolOnlyToolTarget(t *testing.T) {
	for _, tc := range []struct {
		target string
		valid  bool
	}{{"git_host", false}, {"", false}, {"ordinary", true}} {
		for _, format := range []string{"json", "yaml"} {
			t.Run(tc.target+"/"+format, func(t *testing.T) {
				var err error
				if format == "json" {
					_, err = ParsePackageManifest(fmt.Appendf(nil, `{"name":"probe","version":"1.0.0","description":"probe","transport":"stdio","entry_point":"probe","components":{"git_host":{"enabled":true,"protocol_only":true},"tools":{"enabled":true,"protocol_only":true},"ordinary":{"enabled":true}},"bundle":{"tools":[{"name":"probe","component":%q,"schema":{"type":"object"}}]}}`, tc.target))
				} else {
					_, err = ParseManifest(fmt.Appendf(nil, "name: probe\nversion: 1.0.0\ntransport: stdio\nbinary: probe\ncomponents:\n  git_host: {enabled: true, protocol_only: true}\n  tools: {enabled: true, protocol_only: true}\n  ordinary: {enabled: true}\nbundle:\n  tools:\n    - {name: probe, component: %q, schema: {type: object}}\n", tc.target))
				}
				if tc.valid && err != nil {
					t.Fatal(err)
				}
				if !tc.valid && (err == nil || !strings.Contains(err.Error(), "protocol_only")) {
					t.Fatalf("tool targeting protocol_only component accepted or misdiagnosed: %v", err)
				}
			})
		}
	}
}

func TestProtocolOnlyTransportRefusesNonProtocolCalls(t *testing.T) {
	for _, kind := range []string{"http", "stdio"} {
		t.Run(kind, func(t *testing.T) {
			pm := NewPluginManager()
			t.Cleanup(func() { _ = pm.Close() })
			manifest := &Manifest{Name: "probe", Version: "1.0.0", Transport: kind, Endpoint: "https://fixture.invalid",
				Components: NewComponentMap(map[string]*Component{"git_host": {Enabled: true, ProtocolOnly: true}, "ordinary": {Enabled: true}})}
			if kind == "stdio" {
				executable, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				manifest.Binary = filepath.Join(t.TempDir(), "plugin")
				launcher := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run=^TestProtocolOnlyTransportChild$ -- protocol-only-child\n", strings.ReplaceAll(executable, "'", "'\\''"))
				if err := os.WriteFile(manifest.Binary, []byte(launcher), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := pm.Load([]DiscoveredPlugin{{Manifest: manifest, Source: SourceEmbedded}}); err != nil {
				t.Fatal(err)
			}
			local, _ := pm.GetPlugin(manifest.Name)
			var calls atomic.Int32
			if httpTransport, ok := local.Transport.(*HTTPTransport); ok {
				httpTransport.client.Transport = protocolOnlyRoundTrip(func(*http.Request) (*http.Response, error) {
					calls.Add(1)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				})
			}
			reconcile := func() {
				t.Helper()
				if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
					t.Fatal(err)
				}
			}
			reconcile()
			call := func(transport Transport, component, method string) error {
				_, err := transport.Send(t.Context(), &Request{Type: TypeRequest, Component: component, Method: method, Params: json.RawMessage("{}")})
				return err
			}
			if err := call(local.Transport, "docs", "list"); err != nil {
				t.Fatalf("ordinary control: %v", err)
			}
			pm.LoadDiscoveredWithTransport(DiscoveredPlugin{Source: SourceProject, Manifest: &Manifest{
				Name: "higher", Components: NewComponentMap(map[string]*Component{"ordinary": {Enabled: true}}),
			}}, &mockTransport{})
			reconcile()

			if err := call(local.Transport, "git_host", "read_target"); err != nil {
				t.Fatalf("direct Git call: %v", err)
			}
			before := calls.Load()
			transports := []Transport{local.Transport}
			if stdio, ok := local.Transport.(*RecoverableTransport); ok {
				transports = append(transports, stdio.CurrentTransport())
			}
			for _, transport := range transports {
				for _, component := range []string{"docs", "skills", "tools", "meta"} {
					err := call(transport, component, "list")
					var refusal *ProtocolError
					if !errors.As(err, &refusal) || refusal.Code != wire.ProtocolCodeForbidden || refusal.ErrorKind() != "protocol_only_component" {
						t.Errorf("protocol_only transport %s: want FORBIDDEN/protocol_only_component, got %v", component, err)
					}
				}
			}
			if got := calls.Load(); got != before {
				t.Errorf("protocol_only transport sent %d refused calls", got-before)
			}
		})
	}
}

func TestProtocolOnlyTransportChild(t *testing.T) {
	if os.Args[len(os.Args)-1] != "protocol-only-child" {
		return
	}
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(2)
	}
	if err := writer.WriteFrame(InitResponse{
		Type: TypeInitResponse, Name: "probe", Version: "1.0.0", ProtocolVersion: wire.ProtocolVersion,
		Components: []string{"git_host", "docs", "skills", "tools", "meta", "ordinary"},
	}); err != nil {
		os.Exit(2)
	}
	for {
		frame, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			os.Exit(0)
		}
		var req Request
		if err != nil || json.Unmarshal(frame, &req) != nil {
			os.Exit(2)
		}
		if req.Type == TypeShutdown {
			os.Exit(0)
		}
		if err := writer.WriteFrame(Response{Type: TypeResponse, RequestID: req.RequestID, Result: json.RawMessage("{}")}); err != nil {
			os.Exit(2)
		}
	}
}

type protocolOnlyRoundTrip func(*http.Request) (*http.Response, error)

func (f protocolOnlyRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestProtocolOnlyToolTargetDuringCensus(t *testing.T) {
	const manifest = "name: probe\nversion: 1.0.0\ntransport: stdio\nbinary: plugin-binary\ncomponents:\n  probe: {enabled: true, protocol_only: true}\nbundle:\n  tools:\n    - {name: fixture, component: %s, schema: {type: object}}\n"
	candidates := fstest.MapFS{
		"staged/probe/plugin.yaml": {Data: fmt.Appendf(nil, manifest, "tools")},
	}
	names, err := censusRawStagedNames(t.Context(), candidates)
	if err != nil || !slices.Equal(names, []string{"plugin-binary"}) {
		t.Fatalf("ordinary census names = %v, err = %v", names, err)
	}
	candidates["staged/probe/plugin.yaml"].Data = fmt.Appendf(nil, manifest, "probe")
	names, err = censusRawStagedNames(t.Context(), candidates)
	if len(names) != 0 || err == nil || !strings.Contains(err.Error(), "protocol_only") {
		t.Fatalf("protocol_only census admitted invalid manifest: names=%v err=%v", names, err)
	}
}
