package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestWorkerStartupWithoutDaemonDeclarer(t *testing.T) {
	root := characterizationCLIIsolation(t)
	capacityCommittedRepo(t, root)
	adapter := daemon.DefaultConfig().Executors[0].Adapter
	capacityLookup(t, adapter)
	cfg := capacityConfig(1, capacityExecutor("fixture", adapter, 1))
	cfg.WorkspacePolicy = daemon.WorkspacePolicyDedicated
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gatesTrace := filepath.Join(root, "gates.trace")
	reviewTrace := filepath.Join(root, "review.trace")
	fixture := func(component, trace string) plugin.DiscoveredPlugin {
		t.Helper()
		script := filepath.Join(root, "run-"+component)
		// Open the parent-owned trace in the launcher and pass it on fd 3.
		body := "#!/bin/sh\nexec " + strconv.Quote(binary) +
			" -test.run=^TestWorkerStartupTraceChild$ -- startup-trace-child " + component + " 3>" + strconv.Quote(trace) + "\n"
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		return plugin.DiscoveredPlugin{Source: plugin.SourceProject, Dir: root, Manifest: &plugin.Manifest{
			Name: component + "-fixture", Version: "1.0.0", Transport: "stdio", Binary: script,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				component: {Enabled: true, HandlesGateTypes: []string{"fixture_check"}},
			}),
		}}
	}
	gates, review := fixture("gates", gatesTrace), fixture("review", reviewTrace)
	oldDiscovery := workerPluginDiscoverEnabled
	t.Cleanup(func() { workerPluginDiscoverEnabled = oldDiscovery })
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{gates, review}, nil
	}

	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	err = runWorkerMode(cmd, cfg, root, executor.VerbosityQuiet, "fixture-worker", func() error {
		t.Error("worker published readiness without a task backend")
		return nil
	}, runtimepath.Inputs{})
	if err == nil || !strings.Contains(err.Error(), "no worker task backend available") {
		t.Fatalf("wanted task backend refusal, got %v", err)
	}
	if _, err := os.Stat(reviewTrace); !os.IsNotExist(err) {
		t.Fatalf("review plugin should stay inactive, got stat error %v", err)
	}
	trace, err := os.ReadFile(gatesTrace)
	if err != nil {
		t.Fatal(err)
	}
	// Startup manually activates the catalog before checking for a backend.
	// The handshake starts its transport, but no routed request reaches it.
	if got := string(trace); got != transport.TypeInit+"\n" {
		t.Fatalf("gates trace = %q, want only the activation handshake", got)
	}
	t.Log("gates handshook, review stayed inactive, and startup refused before any component RPC or registration")
}

func TestWorkerStartupTraceChild(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "startup-trace-child" {
		return
	}
	if err := traceWorkerStartup(args[len(args)-1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func traceWorkerStartup(component string) (err error) {
	trace := os.NewFile(3, "startup trace")
	defer func() { err = errors.Join(err, trace.Close()) }()
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	for {
		frame, err := reader.ReadFrame()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		kind, err := reader.PeekType(frame)
		if err != nil {
			return err
		}
		if kind == transport.TypeShutdown {
			return nil
		}
		if _, err := fmt.Fprintln(trace, kind); err != nil {
			return err
		}
		if kind != transport.TypeInit {
			return fmt.Errorf("unexpected frame %q", kind)
		}
		err = writer.WriteFrame(transport.InitResponse{
			Type: transport.TypeInitResponse, Name: component + "-fixture", Version: "1.0.0",
			ProtocolVersion: transport.ProtocolVersion, Components: []string{component},
		})
		if err != nil {
			return err
		}
	}
}
