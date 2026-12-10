//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const deliveryCLITask = "undelivered-cli-task"

func TestWorkerDeliveryProtocolChild(t *testing.T) {
	if os.Getenv("WEFT_TERMINAL_TEST_ROLE") != "protocol" {
		return
	}
	if err := serveDeliveryProtocol(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
func serveDeliveryProtocol() error {
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	leased := false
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
		switch kind {
		case transport.TypeInit:
			err = writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "delivery-fixture", Version: "1.0.0", Components: []string{"daemon"}, ProtocolVersion: transport.ProtocolVersion})
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			var request transport.Request
			if err := json.Unmarshal(frame, &request); err != nil {
				return err
			}
			response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID}
			var result any = map[string]any{}
			switch request.Method {
			case transport.MethodPing:
				result = transport.NewPingResponse(time.Now())
			case daemonproto.MethodWorkerRegister:
				result = coreworker.RegisterResponse{Accepted: true, WorkerID: "fixture-worker", HeartbeatInterval: time.Second}
			case daemonproto.MethodWorkerHeartbeat:
				result = coreworker.HeartbeatResponse{OK: true}
			case public.MethodWorkerLease:
				selection, err := public.DecodeWorkerLeaseParamsForRecovery(request.Params)
				if err != nil {
					return err
				}
				result = public.WorkerLeaseResult{ProcessDrainVersion: selection.ProcessDrainVersion, ProcessHost: selection.ProcessHost}
				if !leased {
					leased = true
					run := wireRun("fixture-token")
					run.Lease.Generation = "1"
					result = public.WorkerLeaseResult{ProcessDrainVersion: selection.ProcessDrainVersion, ProcessHost: selection.ProcessHost, RunContractVersion: 1, Run: run, ExecutionID: "fixture-execution", TaskID: deliveryCLITask, LeaseToken: "fixture-token", LeaseGeneration: "1", LeaseTimeout: time.Minute, RequiredEngine: "absent-engine", TaskSpec: json.RawMessage(`{}`)}
				}
			case public.MethodWorkerRenew:
				var binding public.WorkerExecutionBinding
				if err := json.Unmarshal(request.Params, &binding); err != nil {
					return err
				}
				now := time.Now()
				result = coreworker.LeaseRenewal{Lease: *binding.Lease, ServerTime: now, ExpiresAt: now.Add(time.Minute)}
			case public.MethodWorkerFail:
				var p public.WorkerFailParams
				if err := json.Unmarshal(request.Params, &p); err != nil {
					return err
				}
				if p.ExecutionID != "fixture-execution" || p.LeaseToken != "fixture-token" {
					return errors.New("wrong terminal acquisition")
				}
				// The parent supplies its private fixture directory to this test subprocess.
				if err := os.WriteFile(filepath.Join(os.Getenv("WEFT_TERMINAL_TEST_ROOT"), "terminal-entered"), []byte(deliveryCLITask), 0600); err != nil { // #nosec G703 -- Parent-owned test fixture.
					return err
				}
				continue
			}
			response.Result, err = json.Marshal(result)
			if err == nil {
				err = writer.WriteFrame(response)
			}
		default:
			return fmt.Errorf("unexpected frame %s", kind)
		}
		if err != nil {
			return err
		}
	}
}
func TestWorkerDeliveryCLIChild(t *testing.T) {
	if os.Getenv("WEFT_TERMINAL_TEST_ROLE") != "cli" {
		return
	}
	withProcessRecoveryFakeIdentity(t)
	binary := os.Getenv("WEFT_TERMINAL_TEST_PLUGIN")
	capacityLookup(t, "codex")
	DaemonCapabilityRegistry = capability.New()
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{{Source: plugin.SourceUser, Dir: filepath.Dir(binary), Manifest: &plugin.Manifest{Name: "delivery-fixture", Version: "1.0.0", Transport: "stdio", Binary: binary, Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery, Category: "execution", Trust: "local"}, {Name: "daemon:worker-lifecycle", Category: capability.Worker, Trust: "local"}}}})}}}, nil
	}
	os.Args = []string{"weft", "worker", "start"}
	Execute()
	os.Exit(0)
}
func TestWorkerStartUndeliveredTaskExitsNonzeroWithStderr(t *testing.T) {
	cliartifact.ParallelProcess(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := capacityProject(t, "max_concurrent: 1\nworker:\n  poll_interval: 10ms\nexecutors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 1\n")
	home := t.TempDir()
	dir := filepath.Join(home, ".weft", "plugins", "delivery-fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "protocol")
	quoted := "'" + strings.ReplaceAll(exe, "'", "'\\''") + "'"
	quotedRoot := "'" + strings.ReplaceAll(root, "'", "'\\''") + "'"
	script := "#!/bin/sh\nexport WEFT_TERMINAL_TEST_ROLE=protocol\nexport WEFT_TERMINAL_TEST_ROOT=" + quotedRoot + "\nexec " + quoted + " -test.run='^TestWorkerDeliveryProtocolChild$'\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("name: delivery-fixture\nversion: 1.0.0\ntransport: stdio\nbinary: %s\ncomponents:\n  daemon:\n    enabled: true\n    capabilities:\n      - name: daemon:worker-lifecycle\n        category: worker\n        trust: local\n", binary)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.yaml"), []byte("plugins:\n  disabled: [weft-local]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, exe, "-test.run=^TestWorkerDeliveryCLIChild$")
	command.Dir = root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	command.Env = runtimeenv.WorkerEnv(append(os.Environ(), "HOME="+home, "WEFT_PROJECT_ROOT="+root, "WEFT_TERMINAL_TEST_ROLE=cli", "WEFT_TERMINAL_TEST_ROOT="+root, "WEFT_TERMINAL_TEST_PLUGIN="+binary, "WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS=1", "WEFT_WORKER_CREDENTIAL=", "WEFT_WORKER_API_URL=", "WEFT_API_TOKEN=", "WEFT_AUTH_TOKEN="))
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	barrier := false
	for !barrier {
		select {
		case err := <-done:
			t.Fatalf("CLI ended before terminal entry: %v\n%s\n%s", err, stdout.String(), stderr.String())
		case <-ctx.Done():
			<-done
			t.Fatalf("CLI did not reach terminal entry\n%s", stderr.String())
		case <-ticker.C:
			content, err := os.ReadFile(filepath.Join(root, "terminal-entered"))
			barrier = err == nil && string(content) == deliveryCLITask
		}
	}
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = <-done
	if ctx.Err() != nil {
		t.Fatalf("CLI watchdog ended process: %v\n%s", err, stderr.String())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() <= 0 {
		t.Fatalf("worker start must exit normally nonzero for undelivered task: %v\n%s", err, stderr.String())
	}
	named := false
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, "Error: ") && strings.Contains(line, deliveryCLITask) {
			named = true
		}
	}
	if !named {
		t.Fatalf("CLI Error line must name its undelivered task\n%s", stderr.String())
	}
}
