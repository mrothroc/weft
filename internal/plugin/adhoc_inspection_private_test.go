package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestIssuerInspectionPrivacyBeforeSendAndReplacement(t *testing.T) {
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", filepath.Join(os.Getenv("HOME"), ".weft"))
	directory := filepath.Join(root, ".weft", "plugins", "private-fixture")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	files, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	write := func(name, value string, mode os.FileMode) error {
		file, err := files.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		_, err = io.WriteString(file, value)
		return errors.Join(err, file.Close())
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := "'" + strings.ReplaceAll(self, "'", "'\"'\"'") + "'"
	script := "#!/bin/sh\nexport GO_WEFT_TEST_ISOLATED=1 PRIVATE_DIAGNOSTICS_STARTUP=1\nexec " + quote + " -test.run=^TestPrivateDiagnosticsChild$ -- private-diagnostics-child\n"
	if err := write("provider", script, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "name: private-fixture\nversion: 1.0.0\ntransport: stdio\nbinary: provider\ncomponents:\n  daemon:\n    enabled: true\n    config:\n      adhoc_issuer_inspection: verification-only-v1\n"
	if err := write("plugin.yaml", manifest, 0600); err != nil {
		t.Fatal(err)
	}
	buildSnapshot := func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot {
		return coreplugin.ConfigSnapshot{}
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	if session, err := OpenAdhocIssuerInspection(expired, root, "private-fixture", runtimepath.Capture(), buildSnapshot); session != nil || !errors.Is(err, context.DeadlineExceeded) {
		if session != nil {
			_ = session.Close()
		}
		t.Fatalf("expired issuer inspection returned %v, want a deadline refusal before activation", err)
	}
	session, err := OpenAdhocIssuerInspection(t.Context(), root, "private-fixture", runtimepath.Capture(), buildSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	owner, _ := session.manager.GetPlugin("private-fixture")
	rt := owner.Transport.(*RecoverableTransport)
	assertBuffers := func(stage string) {
		t.Helper()
		transport := rt.CurrentTransport()
		transport.mu.Lock()
		private := transport.privateDiagnostics
		progress, err := json.Marshal(transport.initDiagnostics.Snapshot())
		transport.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if !private || len(transport.Stderr()) != 0 {
			t.Fatalf("%s retained startup diagnostics before Send", stage)
		}
		assertPrivateDiagnosticOutput(t, string(progress))
	}
	// Startup stderr precedes the completed handshake. No request can relatch
	// privacy here, so this assertion independently exercises the pre-spawn latch.
	assertBuffers("initial child")
	first := rt.CurrentTransport()
	if err := rt.restartIdle(); err != nil {
		t.Fatal(err)
	}
	if first == rt.CurrentTransport() {
		t.Fatal("replacement not reached")
	}
	assertBuffers("replacement child")
	if rt.ActiveRequests() != 0 {
		t.Fatal("inspection privacy probe sent a request")
	}
}

func TestIssuerInspectionInitialHandshakeUsesCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		stdin := &issuerHandshakeDeadlineWriter{ctx: ctx}
		stdio := NewStdioTransport("unused")
		stdio.stdin = stdin
		pm := NewPluginManager()
		pm.plugins["fixture"] = &ManagedPlugin{Transport: stdio, State: StateLoaded, ActiveComps: make(map[string]bool)}
		err := pm.activate(ctx, "fixture", []string{"daemon"})
		want, _ := ctx.Deadline()
		if !errors.Is(err, context.DeadlineExceeded) || !stdin.deadline.Equal(want) {
			t.Fatalf("initial handshake got deadline %v and error %v, want %v and DeadlineExceeded", stdin.deadline, err, want)
		}
		if !stdin.closed || pm.plugins["fixture"].State != StateFailed {
			t.Fatal("expired initial handshake left its transport open or provider active")
		}
	})
}

type issuerHandshakeDeadlineWriter struct {
	ctx      context.Context
	deadline time.Time
	closed   bool
}

func (w *issuerHandshakeDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	if w.deadline.IsZero() {
		w.deadline = deadline
	}
	return nil
}

func (w *issuerHandshakeDeadlineWriter) Write([]byte) (int, error) {
	<-w.ctx.Done()
	return 0, os.ErrDeadlineExceeded
}

func (w *issuerHandshakeDeadlineWriter) Close() error {
	w.closed = true
	return nil
}

func TestIssuerInspectionBundledColdCacheRemainsReadOnly(t *testing.T) {
	root := t.TempDir()
	cache := bundledCacheOverrideFixture(t)
	selected, _, _, err := inspectionSelection(root, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Source != SourceBundled {
		t.Fatalf("expected bundled owner, got %v", selected.Source)
	}
	session, err := OpenAdhocIssuerInspection(t.Context(), root, selected.Manifest.Name, runtimepath.Capture(),
		func(string, *config.Config, []DiscoveredPlugin) coreplugin.ConfigSnapshot {
			return coreplugin.ConfigSnapshot{}
		})
	if session != nil {
		t.Fatalf("unexpected issuer session, close: %v", session.Close())
	}
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol.ErrorKind() != "adhoc_issuer_context_inspection_unavailable" {
		t.Fatalf("expected cold cache refusal, got %v", err)
	}
	if _, err := os.Lstat(cache); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("issuer inspection touched the cache: %v", err)
	}
}
