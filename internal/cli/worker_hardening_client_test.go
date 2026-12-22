//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
)

func hardeningTransientWire(binding executor.LeaseBinding) *transport.ProtocolError {
	return daemonproto.RenewalTransientError(&executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "renewal_update"})
}

func hardeningNativeBackend(t *testing.T) *pluginWorkerBackend {
	t.Helper()
	defer hardeningHostPhase(t, "native-host-start")()
	binary, root := os.Getenv("GO_WORKER_HARDENING_PROVIDER"), os.Getenv("WEFT_PROJECT_ROOT")
	if binary == "" || root == "" {
		t.Fatal("missing native provider bootstrap")
	}
	// A test-owned shell reports the actual Go child's status even when the
	// transport has already retired after EOF. It never rewrites protocol bytes.
	private := t.TempDir()
	wrapper, status := filepath.Join(private, "provider"), filepath.Join(private, "provider-exit")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	script := fmt.Sprintf("#!/bin/sh\numask 077\n%s -test.run='^TestWorkerHardeningNativeProviderFixture$' -test.count=1\nrc=$?\nprintf '%%s\\n' \"$rc\" > %s\nexit \"$rc\"\n", quote(binary), quote(status))
	if err := hardeningWriteFile(filepath.Clean(wrapper), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransport(wrapper)
	for _, key := range []string{"HOME", "WEFT_HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_PROJECT_ROOT", "GO_WEFT_TEST_ISOLATED", "GO_WORKER_HARDENING_PROVIDER_ACTIVE", "GO_WORKER_HARDENING_CLOCK"} {
		tr.SetEnv(key, os.Getenv(key))
	}
	tr.SetEnv("GO_WORKER_HARDENING_PROVIDER_ACTIVE", "1")
	tr.SetEnv("WEFT_WORKER_CREDENTIAL", "")
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer hardeningHostPhase(t, "native-host-teardown")()
		if err := tr.Close(); err != nil {
			t.Errorf("native provider close: %v", err)
		}
		data, err := hardeningReadFile(filepath.Clean(status))
		if err != nil {
			hardeningConformanceFailure(t, "native provider own exit receipt missing")
		}
		if strings.TrimSpace(string(data)) != "0" {
			hardeningConformanceFailure(t, "native provider own exit status=%q", strings.TrimSpace(string(data)))
		}
		stderr := string(tr.Stderr())
		if strings.Contains(stderr, "DATA RACE") {
			hardeningConformanceFailure(t, "native provider race diagnostic observed")
		}
		for _, timing := range hardeningProviderTimings(stderr) {
			_, _ = fmt.Fprintln(os.Stderr, timing)
		}
	})
	if _, err := plugin.ExchangeHandshake(tr, slog.Default(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	data, err := hardeningReadFile(filepath.Clean(os.Getenv("GO_WORKER_HARDENING_MANIFEST")))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin(manifest.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: tr})
	t.Cleanup(func() { _ = manager.Close() })
	leaser, _, _ := NewPluginWorkerBackend(plugin.NewComponentRouter(manager))
	return leaser.(*pluginWorkerBackend)
}

// The transport retains a stderr tail shared with ordinary provider logs. Only
// forward WH_RENEW_LEASE and WH_COMPLETE timing records with an exact line-start
// tag and valid fields.
func hardeningProviderTimings(stderr string) []string {
	var timings []string
	for line := range strings.SplitSeq(stderr, "\n") {
		fields, tagged := strings.CutPrefix(line, "WH_RENEW_LEASE at=")
		if !tagged {
			fields, tagged = strings.CutPrefix(line, "WH_COMPLETE at=")
		}
		if !tagged {
			continue
		}
		stamp, rest, stamped := strings.Cut(fields, " elapsed=")
		if !stamped || stamp == "" {
			continue
		}
		elapsed, rest, _ := strings.Cut(rest, " ok=")
		ok, worker, _ := strings.Cut(rest, " worker=")
		duration, durationErr := time.ParseDuration(elapsed)
		workerID, workerErr := strconv.Unquote(worker)
		if durationErr == nil && duration > 0 && (ok == "true" || ok == "false") && workerErr == nil && workerID != "" {
			timings = append(timings, line)
		}
	}
	return timings
}

func TestWorkerHardeningProviderRenewalTimings(t *testing.T) {
	want := []string{
		`WH_RENEW_LEASE at=2026-11-30T12:00:00.000000001Z elapsed=3.4s ok=false worker="renewing-3"`,
		`WH_RENEW_LEASE at=2026-11-30T12:00:00.000000002Z elapsed=472µs ok=true worker="worker with spaces"`,
	}
	stderr := strings.Join([]string{
		`elapsed=1s ok=true worker="first line truncated by the stderr ring"`,
		`time=2026-11-30T12:00:00Z level=INFO msg="provider request"`,
		want[0],
		`time=2026-11-30T12:00:01Z level=WARN msg="WH_RENEW_LEASE at=2026-11-30T12:00:00.000000003Z elapsed=1s ok=true worker=ignored"`,
		`WH_RENEW_LEASE at=2026-11-30T12:00:00.000000004Z elapsed=slow ok=true worker="renewing-4"`,
		`WH_RENEW_LEASE at=2026-11-30T12:00:00.000000005Z elapsed=1s ok=true worker="renewing-2" trailing provider log`,
		want[1],
		`WH_RENEW_LEASE at=2026-11-30T12:00:00.000000006Z elapsed=25ms ok=true worker="truncated`,
	}, "\n")
	if got := hardeningProviderTimings(stderr); !slices.Equal(got, want) {
		t.Fatalf("provider renewal timings = %q, want %q", got, want)
	}
}

func TestWorkerHardeningProviderCompleteTimings(t *testing.T) {
	want := []string{
		`WH_COMPLETE at=2026-11-30T12:00:01.000000001Z elapsed=12.5ms ok=true worker="completing-1"`,
		`WH_COMPLETE at=2026-11-30T12:00:02.000000002Z elapsed=1.2s ok=false worker="completing-2"`,
	}
	stderr := strings.Join([]string{
		`time=2026-11-30T12:00:00Z level=INFO msg="provider request"`,
		`WH_COMPLETE at=2026-11-30T12:00:00Z elapsed=1s ok=true worker=unquoted`,
		want[0],
		`WH_COMPLETE at=2026-11-30T12:00:00Z elapsed=0s ok=true worker="completing-3"`,
		want[1],
		`WH_COMPLETE at= elapsed=1s ok=true worker="completing-4"`,
	}, "\n")
	if got := hardeningProviderTimings(stderr); !slices.Equal(got, want) {
		t.Fatalf("provider complete timings = %q, want %q", got, want)
	}
}

type hardeningLeaseControlTransport struct {
	progressWireTransport
	mode string
}

func (tr *hardeningLeaseControlTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	var params daemonproto.WorkerLeaseParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, err
	}
	if tr.mode == "no_work" {
		return &plugin.Response{Result: json.RawMessage("null")}, nil
	}
	ref := executor.LeaseRef{Token: "control-token", Generation: "control-generation"}
	out := daemonproto.WorkerLeaseResult{RunContractVersion: 2, Run: executor.RunBinding{RunID: "control-run", ProviderAdmissionKey: "control-admission", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: ref}, ExecutionID: "control-execution", TaskID: "control-task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, LeaseTimeout: time.Second, RequiredEngine: "control-engine", TaskSpec: json.RawMessage(`{}`), ProcessDrainVersion: params.ProcessDrainVersion, ProcessHost: params.ProcessHost}
	switch tr.mode {
	case "malformed":
		out.Run.Lease.Generation = "other"
	case "selection":
		out.ProcessHost.BootID = "other"
	}
	raw, err := json.Marshal(out)
	return &plugin.Response{Result: raw}, err
}
func hardeningLeaseCodecControls(t *testing.T) *executor.TaskLease {
	t.Helper()
	var valid *executor.TaskLease
	for _, mode := range []string{"valid", "no_work", "malformed", "selection"} {
		tr := &hardeningLeaseControlTransport{mode: mode}
		manager := plugin.NewPluginManager()
		manifest := &plugin.Manifest{Name: "decoder-control", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: daemonproto.CapabilityProcessDrainRecovery}}}})}
		manager.InsertTestPlugin(manifest.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: tr})
		leaser, _, _ := NewPluginWorkerBackend(plugin.NewComponentRouter(manager))
		lease, err := leaser.LeaseTask(t.Context())
		_ = manager.Close()
		switch mode {
		case "valid":
			if err != nil || lease == nil || lease.TaskID != "control-task" {
				hardeningConformanceFailure(t, "production lease decoder rejected valid control: %v", err)
			}
			valid = lease
		case "no_work":
			if !errors.Is(err, executor.ErrNoTasks) || lease != nil {
				hardeningConformanceFailure(t, "production no-work sentinel control failed")
			}
		default:
			if err == nil || lease != nil {
				hardeningConformanceFailure(t, "production lease decoder accepted %s control", mode)
			}
		}
	}
	return valid
}

func hardeningHostBootstrap(t *testing.T) {
	t.Helper()
	temporary := os.TempDir()
	canonical, err := filepath.EvalSymlinks(temporary)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_PROJECT_ROOT"} {
		path := os.Getenv(key)
		inside := false
		for _, base := range []string{temporary, canonical} {
			relative, err := filepath.Rel(base, path)
			if err == nil && relative != "." && filepath.IsLocal(relative) {
				inside = true
			}
		}
		if !inside {
			t.Fatalf("%s is not a private temporary bootstrap path", key)
		}
		info, err := hardeningStat(filepath.Clean(path))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("%s must be a private directory with mode 0700", key)
		}
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" || os.Getenv("WEFT_HOME") != filepath.Join(os.Getenv("HOME"), ".weft") {
		t.Fatal("invalid isolated home bootstrap")
	}
}

// The parent supplies validated private fixture paths. Anchor each operation to
// its parent directory so the access cannot escape through a raced final link.
func hardeningReadFile(path string) ([]byte, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Content/result errors are authoritative; root close is cleanup only.
	return files.ReadFile(filepath.Base(path))
}

func hardeningWriteFile(path string, data []byte, mode os.FileMode) error {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }() // Preserve the write result; root close is cleanup only.
	return files.WriteFile(filepath.Base(path), data, mode)
}

func hardeningStat(path string) (os.FileInfo, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Preserve the stat result; root close is cleanup only.
	return files.Stat(filepath.Base(path))
}

func hardeningHostPhase(t *testing.T, phase string) func() {
	t.Helper()
	began := time.Now()
	return func() {
		t.Logf("cost_phase test=%q phase=%s wall_seconds=%.6f", t.Name(), phase, time.Since(began).Seconds())
	}
}
