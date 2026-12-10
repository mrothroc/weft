package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostplugin "wefthq.dev/weft/internal/plugin"
)

func TestPluginStartup_AbsentStoreReadPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, grant string
		alternate   bool
		invalid     bool
	}{
		{name: "canonical-no-grant"},
		{name: "canonical-host-grant", grant: "1"},
		{name: "typo-no-grant", alternate: true},
		{name: "typo-disabled-grant", grant: "0", alternate: true},
		{name: "typo-unknown-grant", grant: "unexpected", alternate: true},
		{name: "typo-empty-grant", grant: "1", alternate: true},
		{name: "canonical-malformed-grant", grant: `{broken`, invalid: true},
		{name: "canonical-unknown-policy-version", grant: `{"version":2,"refuse":"unsupported"}`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, ".weft")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			canonical := filepath.Join(state, "sdlc.db")
			selected := canonical
			var absentParent string
			if tc.alternate {
				absentParent = filepath.Join(root, "uncreated")
				selected = filepath.Join(absentParent, "store.db")
			}
			tr := startStorePolicyChild(t, root, selected, tc.grant)
			assertChildStoreAbsent(t, selected, absentParent)
			if _, err := sendStorePolicyRequest(t, tr, "docs", "list", "{}"); err != nil {
				t.Fatalf("store-independent request failed: %v", err)
			}
			if tc.invalid {
				_, err := sendStorePolicyRequest(t, tr, "storage", "list", `{"entity":"projects"}`)
				if err == nil || !strings.Contains(err.Error(), "invalid selected-store read policy") {
					t.Errorf("invalid grant did not refuse the read: %v", err)
				}
				assertChildStoreAbsent(t, selected, absentParent)
				return
			}
			if tc.alternate {
				for _, req := range []struct{ method, params string }{
					{"list", `{"entity":"projects"}`},
					{"ping", `{}`},
				} {
					if _, err := sendStorePolicyRequest(t, tr, "storage", req.method, req.params); err == nil ||
						!strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), canonical) {
						t.Errorf("%s: expected refusal naming %q and %q, got %v", req.method, selected, canonical, err)
					}
					assertChildStoreAbsent(t, selected, absentParent)
					assertChildStoreAbsent(t, canonical, "")
				}
				if _, err := sendStorePolicyRequest(t, tr, "storage", "create", `{"entity":"projects","body":{"name":"demo"}}`); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(selected); err != nil {
					t.Fatalf("explicit write did not create selected store: %v", err)
				}
				assertChildStoreAbsent(t, canonical, "")
				return
			}
			raw, err := sendStorePolicyRequest(t, tr, "storage", "list", `{"entity":"projects"}`)
			if err != nil || string(raw) != `{"data":[]}` {
				t.Errorf("canonical absent list = %s, %v", raw, err)
			}
			raw, err = sendStorePolicyRequest(t, tr, "storage", "ping", "{}")
			if err != nil || string(raw) != `{"ready":true}` {
				t.Errorf("canonical absent ping = %s, %v", raw, err)
			}
			assertChildStoreAbsent(t, selected, absentParent)
			if _, err := sendStorePolicyRequest(t, tr, "storage", "create", `{"entity":"projects","body":{"name":"demo"}}`); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(selected); err != nil {
				t.Fatalf("canonical write did not create the store: %v", err)
			}
			raw, err = sendStorePolicyRequest(t, tr, "storage", "list", `{"entity":"projects"}`)
			if err != nil || !strings.Contains(string(raw), "demo") {
				t.Fatalf("next read did not see the write: %s, %v", raw, err)
			}
		})
	}
}

func startStorePolicyChild(t *testing.T, root, selected, grant string) *hostplugin.StdioTransport {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr := hostplugin.NewStdioTransportNamed(binary, "main-child", "-test.run=^TestWeftLocalMainChild$", "--", "weft-main-helper")
	tr.SetEnv("HOME", t.TempDir())
	tr.SetEnv("WEFT_HOME", t.TempDir())
	tr.SetEnv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	tr.SetEnv("WEFT_RUNTIME_DIR", t.TempDir())
	tr.SetEnv("WEFT_PROJECT_ROOT", root)
	tr.SetEnv("WEFT_DB", selected)
	tr.SetEnv(hostplugin.StoreAbsentReadsEnvKey, grant)
	t.Cleanup(func() {
		if err := tr.Close(); err != nil {
			t.Errorf("close child: %v", err)
		}
	})
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := hostplugin.Handshake(tr, slog.Default()); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	return tr
}

func sendStorePolicyRequest(t *testing.T, tr *hostplugin.StdioTransport, component, method, params string) (json.RawMessage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	resp, err := tr.Send(ctx, &hostplugin.Request{Type: hostplugin.TypeRequest, Component: component, Method: method, Params: json.RawMessage(params)})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	return resp.Result, nil
}

func assertChildStoreAbsent(t *testing.T, selected, absentParent string) {
	t.Helper()
	for _, path := range []string{selected, selected + "-wal", selected + "-shm", selected + "-journal", absentParent} {
		if path == "" {
			continue
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %q to stay absent, stat error = %v", path, err)
		}
	}
}
