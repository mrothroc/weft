//go:build unix

package fullboot

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// TestRemoteSettlementFullBoot boots an activated remote settlement owner
// through the MCP catalog and pool dispatch, survives a lost Apply response,
// and asserts one native resolution and one physical engine start. Its AC 4
// mutation proves response correlation only: the settlement Read response
// handle must match the requesting handle. It does not mutation-prove persisted
// journal authority or provider current-handle fencing.
func TestRemoteSettlementFullBoot(t *testing.T) {
	f := newFixture(t)
	authority, socket := startAuthority(t, f.root)
	f.install(t, socket)
	// Validate the short-address guard's refusal as well as its live listener.
	if socketPath(strings.Repeat("x", len(socket)*8)) == nil {
		t.Fatal("socket bound has no refusal control")
	}
	winnerManifest, err := os.ReadFile(filepath.Join(f.winner, "plugin.yaml"))
	must(t, err)
	decoyManifest, err := os.ReadFile(filepath.Join(f.decoy, "plugin.yaml"))
	must(t, err)
	decoyExecutable, err := os.ReadFile(filepath.Join(f.decoy, "entry"))
	must(t, err)
	// With no project winner the exact decoy executable must actually run.
	must(t, os.Rename(f.winner, f.winner+"-off"))
	// Put the displaced bundle outside discovery, not merely under another name.
	off := filepath.Join(f.evidence, "winner")
	must(t, os.Rename(f.winner+"-off", off))
	control := startMCP(t, f)
	await(t, "eligible decoy refusal marker", func() bool { b, _ := os.ReadFile(f.marker); return len(b) > 0 })
	control.close(t)
	baseline, err := os.ReadFile(f.marker)
	must(t, err)
	must(t, os.Rename(off, f.winner))
	// Missing dependency is a positive control of discovered-name inclusion.
	decoyOff := filepath.Join(f.evidence, "decoy")
	must(t, os.Rename(f.decoy, decoyOff))
	missing := startMCP(t, f)
	if callable(t, missing, "settlement_fixture") {
		t.Fatal("winner admitted without discovered dependency")
	}
	missing.close(t)
	must(t, os.Rename(decoyOff, f.decoy))
	// This opt-in changes only the temporary manifest. The first implementation
	// evidence run expects the catalog assertion below to fail after auth status
	// has positively established activated capabilities.
	if os.Getenv("WEFT_FULLBOOT_SCHEMA_RED") == "1" {
		broken := strings.Replace(string(winnerManifest), "schema_path: schema.json", "schema_path: missing.json", 1)
		write(t, filepath.Join(f.winner, "plugin.yaml"), broken, 0600)
		t.Logf("temporary manifest schema_path=missing.json original=%x broken=%x", sha256.Sum256(winnerManifest), sha256.Sum256([]byte(broken)))
		t.Cleanup(func() {
			write(t, filepath.Join(f.winner, "plugin.yaml"), string(winnerManifest), 0600)
			restored, err := os.ReadFile(filepath.Join(f.winner, "plugin.yaml"))
			must(t, err)
			if !reflect.DeepEqual(restored, winnerManifest) {
				t.Error("temporary manifest restoration failed")
			}
			t.Logf("temporary manifest restored byte-identically: %x", sha256.Sum256(restored))
		})
	}
	s := startMCP(t, f)
	activated(t, s)
	if !callable(t, s, "settlement_fixture") {
		t.Fatal("activated fixture missing from callable catalog (schema admission)")
	}
	if callable(t, s, "settlement_decoy") {
		t.Fatal("lower-ranked decoy was callable")
	}
	nonce := uuid.NewString()
	created := s.send(t, "tools/call", map[string]any{"name": "settlement_fixture", "arguments": map[string]any{"action": "create", "nonce": nonce}})
	var wire struct {
		Meta struct {
			Serving map[string]string `json:"serving_plugin"`
		} `json:"_meta"`
	}
	must(t, json.Unmarshal(created, &wire))
	if wire.Meta.Serving["id"] != "receipt-settlement" || wire.Meta.Serving["origin"] != "project" {
		t.Fatalf("catalog serving identity: %s", created)
	}
	firstInventory := inspect(t, s)
	if firstInventory.Runtime.Nonce != nonce || firstInventory.Resolutions != 0 || len(firstInventory.Runtime.Queue) != 0 {
		t.Fatalf("creation/absence control: %+v", firstInventory)
	}
	result, pending := s.call(t, "daemon", map[string]any{"action": "list_escalations"})
	if result.IsError || !strings.Contains(jsonString(t, pending), "control") || !strings.Contains(jsonString(t, pending), "decision") {
		t.Fatalf("pending inventory positive control: %+v", result)
	}
	workerResult, workerPending := s.call(t, "worker", map[string]any{"action": "escalations"})
	if workerResult.IsError || !reflect.DeepEqual(workerPending["escalations"], pending["escalations"]) ||
		!reflect.DeepEqual(workerPending["count"], pending["count"]) {
		t.Fatalf("worker pending inventory = %+v, want legacy report %+v", workerPending, pending)
	}
	worker := launch(t, f, "worker", "start", "--quiet")
	await(t, "real worker registration", func() bool { return len(inspect(t, s).Runtime.Workers) == 1 })
	live := func() {
		t.Helper()
		select {
		case <-worker.done:
			t.Fatalf("worker exited during replay: %v\n%s", worker.wait(), worker.logs.String())
		default:
		}
		if len(inspect(t, s).Runtime.Workers) != 1 {
			t.Fatal("replay without registered worker")
		}
	}
	args := map[string]any{"action": "redispatch", "task_id": "task", "model": "receipt-model", "executor": "receipt-engine", "admission_key": "occurrence"}
	live()
	first, identity := s.call(t, "daemon", args)
	if !first.IsError || identity["submission_outcome"] != "accepted" || identity["run_id"] == "" || identity["run_id"] == nil {
		t.Fatalf("lost acknowledgement did not retain accepted identity: %+v %+v", first, identity)
	}
	committed := inspect(t, s)
	queueOnce(t, committed, "pending")
	if !committed.Applied || committed.Resolutions != 1 || len(committed.Receipts) != 1 || committed.Receipts[0].Resolution.EscalationID != "decision" || committed.Receipts[0].Resolution.TaskID != "task" {
		t.Fatalf("native resolution positive control: %+v", committed)
	}
	s.fixture(t, "rotate_reopen", "")
	s.close(t)
	s = startMCP(t, f)
	activated(t, s)
	live()
	stale, retained := s.call(t, "daemon", args)
	sameIdentity(t, identity, retained)
	if !stale.IsError {
		t.Fatal("stale settlement Read response correlation was accepted")
	}
	staleSnapshot := inspect(t, s)
	if staleSnapshot.Substitutions != 1 || !staleSnapshot.CorrelationMismatch {
		t.Fatal("stale response fault was not delivered")
	}
	queueOnce(t, staleSnapshot, "pending")
	live()
	reconciled, after := s.call(t, "daemon", args)
	if reconciled.IsError {
		t.Fatalf("current-envelope recovery: %+v %+v", reconciled, after)
	}
	sameIdentity(t, identity, after)
	queueOnce(t, inspect(t, s), "pending")
	s.fixture(t, "deliver", "")
	await(t, "worker terminal report", func() bool {
		snapshot := inspect(t, s)
		return len(snapshot.Runtime.Queue) > 0 && snapshot.Runtime.Queue[0].State != "pending" && snapshot.Runtime.Queue[0].State != "leased"
	})
	terminal := inspect(t, s)
	queueOnce(t, terminal, "completed")
	if len(terminal.Runtime.Entries) == 0 || terminal.Runtime.Entries[0].From != "" || terminal.Runtime.Entries[0].State != "perform" {
		t.Fatalf("worker did not consume provider-selected entry: %+v", terminal.Runtime.Entries)
	}
	if terminal.Runtime.Queue[0].Lease.Workflow.StartState != "perform" {
		t.Fatal("leased cursor differs from provider answer")
	}
	live()
	replayed, last := s.call(t, "daemon", args)
	if replayed.IsError {
		t.Fatalf("acknowledged replay: %+v", replayed)
	}
	sameIdentity(t, identity, last)
	queueOnce(t, inspect(t, s), "completed")
	// All producers above returned synchronously. Arm only after the final replay,
	// then require a later real registered worker poll to evaluate the queue.
	result, pending = s.call(t, "worker", map[string]any{"action": "escalations"})
	if result.IsError {
		t.Fatalf("settled inventory read: %+v", result)
	}
	rawPending, err := json.Marshal(pending["escalations"])
	must(t, err)
	var remaining []struct{ ID string }
	must(t, json.Unmarshal(rawPending, &remaining))
	if len(remaining) != 1 || remaining[0].ID != "control" {
		t.Fatalf("native pending row/positive control after settlement: %s", rawPending)
	}
	barrier := uuid.NewString()
	s.fixture(t, "barrier", barrier)
	await(t, "post-replay real empty queue poll", func() bool {
		r := inspect(t, s).Runtime
		return r.Barrier == barrier && r.EmptyPoll > r.BarrierPoll && r.EmptyWorker != ""
	})
	live()
	final := inspect(t, s)
	queueOnce(t, final, "completed")
	worker.stop(t)
	s.close(t)
	authority.stop()
	starts, err := os.ReadFile(filepath.Join(f.evidence, "starts"))
	must(t, err)
	completions, err := os.ReadFile(filepath.Join(f.evidence, "completions"))
	must(t, err)
	records := strings.Fields(string(starts))
	if len(records) != 1 || !reflect.DeepEqual(records, strings.Fields(string(completions))) {
		t.Fatalf("physical engine starts/completions: %q / %q", starts, completions)
	}
	pid, err := strconv.Atoi(records[0])
	must(t, err)
	if pid <= 1 {
		t.Fatal("invalid physical start identifier")
	}
	invocation := strconv.Itoa(pid)
	input, err := os.ReadFile(filepath.Join(f.evidence, "stdin-"+invocation)) // #nosec G703 -- Numeric invocation id within the owned evidence directory.
	must(t, err)
	argv, err := os.ReadFile(filepath.Join(f.evidence, "argv-"+invocation)) // #nosec G703 -- Numeric invocation id within the owned evidence directory.
	must(t, err)
	if !strings.Contains(string(input), nonce) || !strings.Contains(string(input), "PERFORM_ENTRY") || strings.Contains(string(input), "BOOTSTRAP_ENTRY") || !strings.Contains(string(argv), "receipt-model") {
		t.Fatalf("physical engine payload/model mismatch: %s / %s", input, argv)
	}
	if final.Resolutions != 1 || !reflect.DeepEqual(committed.Receipts, final.Receipts) {
		t.Fatalf("physical resolution count: %d", final.Resolutions)
	}
	marker, err := os.ReadFile(f.marker)
	must(t, err)
	if !reflect.DeepEqual(marker, baseline) {
		t.Fatal("decoy executed during competing boots")
	}
	for path, want := range map[string][]byte{filepath.Join(f.winner, "plugin.yaml"): winnerManifest, filepath.Join(f.decoy, "plugin.yaml"): decoyManifest, filepath.Join(f.decoy, "entry"): decoyExecutable} {
		got, err := os.ReadFile(path)
		must(t, err)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fixture bytes changed: %s", path)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, ".weft/sdlc.db")); !os.IsNotExist(err) {
		t.Fatalf("remote boot opened local domain store: %v", err)
	}
	methods := map[string]bool{}
	for _, v := range final.Trace {
		methods[v.Method] = true
	}
	for _, method := range []string{"handle", daemon.MethodTaskGet, daemon.MethodTaskDispatchConfig, daemon.MethodHydrateTask, "workflow_start_state", "dispatch_lifecycle_open", "enqueue", "dispatch_settlement_apply", "worker_register", "worker_lease", "worker_complete"} {
		if !methods[method] {
			t.Errorf("missing real provider ingress %s", method)
		}
	}
}

func callable(t *testing.T, s *session, name string) bool {
	t.Helper()
	raw := s.send(t, "tools/list", map[string]any{})
	var v struct {
		Tools []struct {
			Name        string
			Description string
		}
	}
	must(t, json.Unmarshal(raw, &v))
	for _, tool := range v.Tools {
		if tool.Name == name {
			return !strings.Contains(tool.Description, "unavailable") && !strings.Contains(tool.Description, "Unavailable")
		}
	}
	return false
}
func activated(t *testing.T, s *session) {
	t.Helper()
	result, fields := s.call(t, "auth", map[string]any{"action": "status"})
	if result.IsError {
		t.Fatalf("activation status: %+v", fields)
	}
	raw, err := json.Marshal(fields["capabilities"])
	must(t, err)
	var capabilities []struct{ Name, Source, Trust string }
	must(t, json.Unmarshal(raw, &capabilities))
	for _, required := range []string{"daemon:worker-lifecycle", "fixture:settlement"} {
		found := false
		for _, c := range capabilities {
			if c.Name == required && c.Source == "receipt-settlement" && c.Trust == "cloud" {
				found = true
			}
		}
		if !found {
			t.Fatalf("activation source/trust positive control %s: %+v", required, fields)
		}
	}
	t.Log("activation positive control: discovered project capability source and cloud trust")
}
func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	return string(b)
}

type observation struct {
	CorrelationMismatch bool
	Receipts            []daemonproto.DispatchSettlementReceipt
	Runtime             receiptprovider.RuntimeLedger
	Trace               []ingress
	Resolutions         int
	Applied             bool
	Substitutions       int
}

func inspect(t *testing.T, s *session) observation {
	t.Helper()
	fields := s.fixture(t, "inspect", "")
	raw, err := json.Marshal(fields)
	must(t, err)
	var v observation
	must(t, json.Unmarshal(raw, &v))
	return v
}
func queueOnce(t *testing.T, v observation, state string) {
	t.Helper()
	if len(v.Runtime.Queue) != 1 || v.Runtime.Queue[0].State != state {
		t.Fatalf("physical queue history/state: rows=%d want=%s", len(v.Runtime.Queue), state)
	}
	var req dispatch.EnqueueRequest
	must(t, json.Unmarshal(v.Runtime.Queue[0].Request, &req))
	if v.Runtime.Queue[0].Acceptance.Kind != "acceptance" || v.Runtime.Queue[0].Acceptance.Binding.RunID != req.Run.RunID {
		t.Fatal("physical queue insertion lost native acceptance")
	}
	if req.Workflow == nil || req.Workflow.StartState != "perform" || req.Workflow.ProcessName != "receipt-resume" {
		t.Fatalf("accepted payload ignored provider-selected state: %+v", req.Workflow)
	}
	if !strings.Contains(string(req.TaskSpec), v.Runtime.Nonce) {
		t.Fatal("accepted payload lost task nonce")
	}
}
func sameIdentity(t *testing.T, want, got map[string]any) {
	t.Helper()
	for _, key := range []string{"run_id", "session_id", "admission_key"} {
		if want[key] == nil || want[key] == "" || want[key] != got[key] {
			t.Fatalf("accepted %s changed on retry", key)
		}
	}
}
