package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func characterizationCLIIsolation(t *testing.T) string {
	t.Helper()
	for _, key := range []string{"HOME", "WEFT_HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "TMPDIR"} {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, dir)
	}
	for _, key := range []string{"WEFT_DB", "WEFT_API_URL", "WEFT_API_KEY", "WEFT_API_TOKEN", "WEFT_WORKER_API_URL", "WEFT_WORKER_CREDENTIAL", "WEFT_PLUGIN_CONFIG"} {
		t.Setenv(key, "")
	}
	root := canonicalTempDir(t)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	return root
}
func characterizationCLIPlugin(t *testing.T, root, trust string, supplied ...runtimepath.ProcessInputs) (*plugin.PluginManager, *plugin.ManagedPlugin, *fakeDaemonTransport) {
	t.Helper()
	var base string
	if len(supplied) > 0 {
		base, _ = supplied[0].LookupEnv("WEFT_HOME")
	} else {
		base = os.Getenv("WEFT_HOME")
	}
	pm := plugin.NewPluginManager()
	transport := &fakeDaemonTransport{responses: map[string]json.RawMessage{"status": json.RawMessage(`{"task_id":"daemon-owner"}`), "event_poll": json.RawMessage(`{"events":[]}`)}}
	mp := &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "daemon-owner", Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-operator", Trust: trust}, {Name: "daemon:worker-fleet", Trust: trust}}}})}, Dir: filepath.Join(base, "plugins", "daemon-owner"), Source: plugin.SourceUser}, Transport: transport, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}}
	pm.InsertTestPlugin("daemon-owner", mp)
	t.Cleanup(func() {
		if err := pm.Close(); err != nil {
			t.Error(err)
		}
	})
	return pm, mp, transport
}

func TestDaemonDependencyResolutionCharacterization_LockerSelection(t *testing.T) {
	root := characterizationCLIIsolation(t)
	for _, trust := range []string{"local", "unknown", "cloud"} {
		for _, registered := range []bool{false, true} {
			t.Run(fmt.Sprintf("trust=%s/operator-name=%t", trust, registered), func(t *testing.T) {
				pm, _, transport := characterizationCLIPlugin(t, root, trust)
				registry := capability.New()
				if registered {
					registry.Register(capability.Capability{Name: "daemon:worker-operator", Trust: capability.TrustLocal, Source: "unrelated-declarer"})
				}
				loop := &coreworker.WorkerLoop{}
				if locker := selectWorkerTaskLocker(workerDaemonRouter(pm), root); locker != nil {
					loop.SetTaskLocker(locker)
				}
				// The installer accepts a concrete loop with no locker getter. Inspect only
				// nil/type, without unsafe access or executing unrelated worker machinery.
				field := reflect.ValueOf(loop).Elem().FieldByName("taskLocker")
				installed := !field.IsNil()
				if installed != (trust != "cloud") {
					t.Fatalf("installed=%t, want=%t from selected owner trust", installed, trust != "cloud")
				}
				if installed && field.Elem().Type() != reflect.TypeOf(&storeTaskLocker{}) {
					t.Fatalf("installed locker type=%s", field.Elem().Type())
				}
				if len(transport.captured) != 0 {
					t.Fatal("locker installation itself routed a request")
				}
			})
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*plugin.ManagedPlugin)
		want   bool
	}{
		{name: "trusted-user-stdio", want: true},
		{name: "project-source", change: func(mp *plugin.ManagedPlugin) { mp.Discovered.Source = plugin.SourceProject }},
		{name: "project-path", change: func(mp *plugin.ManagedPlugin) {
			mp.Discovered.Dir = filepath.Join(root, ".weft", "plugins", "masquerade")
		}},
		{name: "http", change: func(mp *plugin.ManagedPlugin) { mp.Discovered.Manifest.Transport = "http" }},
		{name: "local-trust", change: func(mp *plugin.ManagedPlugin) {
			mp.Discovered.Manifest.Components.Get("daemon").Capabilities[0].Trust = "local"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, mp, _ := characterizationCLIPlugin(t, root, "cloud")
			if tc.change != nil {
				tc.change(mp)
			}
			registry := capability.New()
			registry.Register(capability.Capability{Name: "daemon:worker-operator", Trust: capability.TrustCloud})
			if got := daemonPluginIsTrustedRemoteWorkerProvider(mp, root, registry); got != tc.want {
				t.Fatalf("trusted remote admission=%t want=%t", got, tc.want)
			}
		})
	}
	t.Run("no-daemon", func(t *testing.T) {
		for _, pm := range []*plugin.PluginManager{nil, plugin.NewPluginManager()} {
			loop := &coreworker.WorkerLoop{}
			if locker := selectWorkerTaskLocker(workerDaemonRouter(pm), root); locker != nil {
				loop.SetTaskLocker(locker)
			}
			if !reflect.ValueOf(loop).Elem().FieldByName("taskLocker").IsNil() {
				t.Fatal("no-daemon installed locker")
			}
			if pm != nil {
				_ = pm.Close()
			}
		}
	})
}

func TestDaemonDependencyResolutionCharacterization_TaskWatchStorageGate(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	root := t.TempDir()
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "WEFT_HOME", t.TempDir()).Inputs
	for _, tc := range []struct {
		name, trust              string
		storageCloud, wantPermit bool
	}{
		{name: "cloud-storage-local-daemon", trust: "local", storageCloud: true},
		{name: "local-storage-cloud-daemon", trust: "cloud", wantPermit: true},
		{name: "cloud-storage-cloud-daemon", trust: "cloud", storageCloud: true, wantPermit: true},
		{name: "local-storage-local-daemon", trust: "local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm, _, transport := characterizationCLIPlugin(t, root, tc.trust, inputs)
			caps := capability.New()
			if tc.storageCloud {
				caps.Register(capability.Capability{Name: "storage:cloud", Trust: capability.TrustCloud, Source: "separate-storage-owner"})
			}
			caps.Register(capability.Capability{Name: "daemon:worker-fleet", Trust: map[string]capability.Trust{"local": capability.TrustLocal, "cloud": capability.TrustCloud}[tc.trust], Source: "daemon-owner"})
			invoke, err := newTaskWatchDaemonInvokeFor(fakeTaskWatchHost{caps: caps, router: plugin.NewComponentRouter(pm)})
			if !tc.wantPermit {
				if err == nil || invoke != nil {
					t.Fatal("local daemon fleet must refuse regardless of storage")
				}
				if !strings.Contains(err.Error(), "daemon-owner") || !strings.Contains(err.Error(), "event_poll") {
					t.Fatalf("unnamed refusal: %v", err)
				}
				if len(transport.captured) != 0 {
					t.Fatal("refusal sent a request")
				}
				return
			}
			if err != nil || invoke == nil {
				t.Fatalf("cloud daemon fleet must permit: %v", err)
			}
			for _, method := range []string{"status", "event_poll"} {
				raw, err := invoke(context.Background(), method, json.RawMessage(`{"task_id":"probe"}`))
				if err != nil || len(raw) == 0 {
					t.Fatalf("%s raw=%s err=%v", method, raw, err)
				}
			}
			if len(transport.captured) != 2 || transport.captured[0].component != "daemon" || transport.captured[0].method != "status" || transport.captured[1].method != "event_poll" {
				t.Fatalf("watch calls=%+v", transport.captured)
			}
		})
	}
}
