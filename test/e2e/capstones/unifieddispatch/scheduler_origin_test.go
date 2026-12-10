//go:build darwin || linux

package unifieddispatch

import (
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func (f *fixture) assertSchedulerTransfer(task string) daemonproto.DispatchLifecycleBinding {
	f.t.Helper()
	var run, namespace string
	var raw, bindingJSON []byte
	if err := f.pub.Env.DB.QueryRow(`SELECT run_id,provider_namespace,scheduler_origin,binding
 FROM dispatch_lifecycle_handles WHERE task_id=? AND authority_kind='submission'`, task).Scan(&run, &namespace, &raw, &bindingJSON); err != nil {
		f.t.Fatalf("scheduler acceptance/transfer row: %v", err)
	}
	receipt, err := daemonproto.DecodeSchedulerDispatchTransferReceipt(raw)
	if err != nil {
		f.t.Fatalf("scheduler accepted origin receipt: %v", err)
	}
	var binding daemonproto.DispatchLifecycleBinding
	if err := json.Unmarshal(bindingJSON, &binding); err != nil {
		f.t.Fatal(err)
	}
	if receipt.Binding != binding || binding.RunID != run || binding.TaskID != task || binding.RepoRoot != f.pub.Env.Root || receipt.Origin.ProviderNamespace != namespace || receipt.Origin.WorkKey != task || receipt.Origin.RepoRoot != f.pub.Env.Root || receipt.Source.TaskID != task || receipt.Source.ProviderNamespace != namespace || receipt.Source.RepoRoot != f.pub.Env.Root || receipt.Origin.AdmissionKey != binding.AdmissionKey {
		f.t.Fatalf("scheduler accepted origin/run/task/queue correlation mismatch")
	}
	var kind string
	db := openDaemonDB(f.t, f)
	if err := db.QueryRow("SELECT operation_kind FROM dispatch_admissions WHERE run_id=?", run).Scan(&kind); err != nil || kind != "scheduler" {
		f.t.Fatalf("scheduler bypassed dispatch Service journal: kind=%q err=%v", kind, err)
	}
	var audit []byte
	if err := f.pub.Env.DB.QueryRow("SELECT receipt FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_transfer'", run).Scan(&audit); err != nil {
		f.t.Fatal(err)
	}
	committed, err := daemonproto.DecodeSchedulerDispatchTransferReceipt(audit)
	if err != nil || committed != receipt {
		f.t.Fatalf("scheduler transfer audit differs from accepted origin: %v", err)
	}
	return binding
}

func (f *fixture) assertSchedulerOrigin(task string) {
	f.t.Helper()
	binding := f.assertSchedulerTransfer(task)
	var run, key string
	if err := f.pub.Env.DB.QueryRow("SELECT run_id,admission_key FROM task_queue WHERE task_id=?", task).Scan(&run, &key); err != nil {
		f.t.Fatalf("scheduler accepted queue row: %v", err)
	}
	if binding.RunID != run || binding.ProviderAdmissionKey != key {
		f.t.Fatal("scheduler accepted origin differs from queue row")
	}
}
