package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestBundledRuntimeWorkerStartup(t *testing.T) {
	// For supplementary coverage, run with WEFT_TEST_PLACEHOLDER_EMBED=1 and a placeholder-only embed.
	realPlaceholder := os.Getenv("WEFT_TEST_PLACEHOLDER_EMBED") == "1"
	for _, name := range []string{"dependent", "same-name", "other-owner", "staged"} {
		if realPlaceholder && name == "staged" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			root := characterizationCLIIsolation(t)
			capacityCommittedRepo(t, root)
			adapter := daemon.DefaultConfig().Executors[0].Adapter
			capacityLookup(t, adapter)
			cfg := capacityConfig(1, capacityExecutor("fixture", adapter, 1))
			cfg.WorkspacePolicy = daemon.WorkspacePolicyDedicated
			trace := filepath.Join(root, "rpc.trace")
			writeBundledWorkerPeer(t, root, trace, name)
			if !realPlaceholder && name != "staged" && name != "same-name" {
				injectMissingWorkerBundle(t)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			ready := false
			err := runWorkerMode(cmd, cfg, root, executor.VerbosityQuiet, "fixture-worker", func() error {
				ready = true
				cancel()
				return nil
			}, runtimepath.Inputs{})
			calls, readErr := os.ReadFile(trace)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
			registered := strings.Contains(string(calls), daemonproto.MethodWorkerRegister+"\n")
			polled := strings.Contains(string(calls), coreproto.MethodWorkerLease+"\n")
			if name == "dependent" {
				var missing *plugin.BundledPluginBinaryMissingError
				if !errors.As(err, &missing) || missing.ErrorCode() != "BUNDLED_PLUGIN_BINARY_MISSING" || !strings.Contains(err.Error(), `bundled plugin "weft-local" has no embedded runtime binary. Rebuild weft with make build.`) || ready || registered || polled {
					t.Fatalf("expected typed refusal before work, got err=%v ready=%v registrations=%v polls=%v", err, ready, registered, polled)
				}
			} else if !ready || !registered || (err != nil && !errors.Is(err, context.Canceled)) {
				t.Fatalf("expected worker readiness, got err=%v ready=%v registrations=%v polls=%v", err, ready, registered, polled)
			}
		})
	}
}

func injectMissingWorkerBundle(t *testing.T) {
	t.Helper()
	discover := workerPluginDiscoverEnabled
	t.Cleanup(func() { workerPluginDiscoverEnabled = discover })
	workerPluginDiscoverEnabled = func(root string, cfg *config.Config, strict ...bool) ([]plugin.DiscoveredPlugin, error) {
		discovered, err := discover(root, cfg, strict...)
		if err != nil {
			return nil, err
		}
		for i, bundle := range discovered {
			if bundle.Source == plugin.SourceBundled && bundle.Manifest.Name == "weft-local" {
				fixture := plugin.NewPluginManager()
				fixture.InsertTestMissingBundledRuntime(bundle.Manifest)
				stub, _ := fixture.GetPlugin(bundle.Manifest.Name)
				discovered[i] = stub.Discovered
				return discovered, nil
			}
		}
		return nil, errors.New("fixture requires the staged bundle")
	}
}

func writeBundledWorkerPeer(t *testing.T, root, trace, variant string) {
	t.Helper()
	name := "worker-fixture"
	if variant == "same-name" {
		name = "weft-local"
	}
	dir := filepath.Join(root, ".weft", "plugins", name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "name: " + name + "\nversion: 1.0.0\ntransport: stdio\nbinary: peer\ncomponents:\n  daemon:\n    enabled: true\n"
	if variant == "same-name" || variant == "other-owner" {
		manifest += "  gates:\n    enabled: true\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + strconv.Quote(binary) + " -test.run=^TestBundledRuntimeWorkerPeer$ -- bundled-worker-peer " + name + " 3>" + strconv.Quote(trace) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "peer"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestBundledRuntimeWorkerPeer(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "bundled-worker-peer" {
		return
	}
	if err := serveBundledWorkerPeer(args[len(args)-1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func serveBundledWorkerPeer(name string) error {
	trace := os.NewFile(3, "worker RPC trace")
	defer func() { _ = trace.Close() }()
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	for {
		frame, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		kind, err := reader.PeekType(frame)
		if err != nil {
			return err
		}
		switch kind {
		case transport.TypeShutdown:
			return nil
		case transport.TypeInit:
			err = writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: name, Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion, Components: []string{"daemon", "gates"}})
		case transport.TypeRequest:
			var req transport.Request
			if err = json.Unmarshal(frame, &req); err != nil {
				return err
			}
			if _, err = fmt.Fprintln(trace, req.Method); err != nil {
				return err
			}
			var result any = map[string]any{}
			if req.Method == daemonproto.MethodWorkerRegister {
				result = coreworker.RegisterResponse{Accepted: true, WorkerID: "fixture-worker", HeartbeatInterval: time.Second}
			}
			raw, err := json.Marshal(result)
			if err != nil {
				return err
			}
			err = writer.WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: raw})
			if err != nil {
				return err
			}
		}
		if err != nil {
			return err
		}
	}
}
