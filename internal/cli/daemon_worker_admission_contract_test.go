package cli

import (
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

func TestWorkerAdmissionContractFollowsInstalledLocker(t *testing.T) {
	root := characterizationCLIIsolation(t)
	local, _, _ := characterizationCLIPlugin(t, root, "local")
	remote, _, _ := characterizationCLIPlugin(t, root, "cloud")
	absent := plugin.NewPluginManager()
	t.Cleanup(func() { _ = absent.Close() })
	for _, tc := range []struct {
		name    string
		manager *plugin.PluginManager
		remote  bool
		want    string
	}{
		{"local", local, false, "bound_lock_ack_v1"},
		{"remote", remote, true, ""},
		{"nil_manager", nil, false, ""},
		{"no_daemon", absent, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var leaser worker.TaskLeaser
			var reporter executor.TaskSource
			switch tc.manager {
			case local:
				leaser, reporter, _ = newPluginWorkerBackend(workerDaemonRouter(local))
			case remote:
				leaser, reporter, _ = newPluginWorkerCredentialBackend(workerDaemonRouter(remote), nil, workercred.Credential{})
			}
			identity := worker.WorkerIdentity{Labels: map[string]string{"worker_admission_contract": "caller-supplied"}}
			var registered worker.WorkerIdentity
			loop := newWorkerLoopWithAdmission(tc.manager, root, leaser, reporter, identity, func(id worker.WorkerIdentity) *worker.WorkerLoop {
				registered = id
				return worker.NewWorkerLoop(leaser, reporter, nil, nil, nil, nil, id, 1, 0, 0)
			})
			if got := registered.Labels["worker_admission_contract"]; got != tc.want {
				t.Fatalf("registration admission contract = %q, want %q", got, tc.want)
			}
			field := reflect.ValueOf(loop).Elem()
			if installed := !field.FieldByName("taskLocker").IsNil(); installed != (tc.want != "") {
				t.Fatalf("locker installed = %t, registration proof = %q", installed, tc.want)
			}
			if tc.want != "" {
				source := field.FieldByName("reporter")
				if source.IsNil() || source.Elem().Type() != reflect.TypeFor[*pluginWorkerBackend]() {
					t.Fatal("labelled loop did not capture the bound Ack reporter")
				}
			}
			if tc.remote && field.FieldByName("reporter").Elem().Type() != reflect.TypeFor[*pluginWorkerCredentialBackend]() {
				t.Fatal("remote reporter changed")
			}
		})
	}
}
