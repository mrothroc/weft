package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocBindingRecoverySessionFromColdCache(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	// Mark the fixture as an initialized project so inspection resolves its own
	// store rather than a keyed runtime state root.
	if err := os.WriteFile(filepath.Join(root, ".weft", "project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	cache := bundledCacheOverrideFixture(t)
	inventory, err := DiscoverInspectionInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	owner := ""
	for _, candidate := range inventory {
		if candidate.Source == SourceBundled && candidate.Manifest.Components.Get("daemon") != nil {
			owner = candidate.Manifest.Name
			break
		}
	}
	if owner == "" {
		t.Fatal("fixture needs a staged bundled daemon")
	}
	session, err := OpenAdhocRecoverySession(t.Context(), root, owner, runtimepath.Capture(), nil, func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot {
		return coreplugin.ConfigSnapshot{}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := session.Close(); err != nil {
			t.Error(err)
		}
	}()
	if entries, err := os.ReadDir(cache); err != nil || len(entries) == 0 {
		t.Fatalf("selected daemon was not materialized: %v", err)
	}
	out, err := session.Call(t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		t.Fatal(err)
	}
	contract, err := daemonproto.DecodeAdhocContractResult(out)
	if err != nil || contract.Audience != owner {
		t.Fatalf("selected daemon contract: %v", err)
	}
	if _, err := session.Call(t.Context(), daemonproto.MethodTaskAdhocApply, nil); err == nil {
		t.Fatal("ordinary task effect was admitted by the recovery session")
	}
	t.Log("cold cache opened the selected daemon; recovery refused ordinary task effects")
}

func TestAdhocBindingRecoverySessionRefusesUnlistedMethodsBeforeRouting(t *testing.T) {
	session := &AdhocRecoverySession{call: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("forbidden method reached the transport")
		return nil, nil
	}}
	for _, method := range []string{daemonproto.MethodTaskAdhocApply, daemonproto.MethodTaskAdhocReserve} {
		if _, err := session.Call(t.Context(), method, nil); err == nil {
			t.Fatalf("method %q was not refused", method)
		}
	}
}
