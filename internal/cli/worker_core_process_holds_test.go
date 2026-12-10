package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func coreProcessHoldProject(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	previous := activeProjectLocation
	location := locateProject(runtimepath.CaptureProcess())
	activeProjectLocation = &location
	t.Cleanup(func() { activeProjectLocation = previous })
	if got := projectRoot(); got != root {
		t.Fatalf("project root = %q, want %q", got, root)
	}
	fleet, drains := workerFleetAdvertised, processDrainListingAdvertised
	workerFleetAdvertised = func() bool { return false }
	processDrainListingAdvertised = func() bool { return false }
	t.Cleanup(func() {
		workerFleetAdvertised, processDrainListingAdvertised = fleet, drains
	})
	return root
}

func coreProcessHoldFixture(t *testing.T) (poolstore.ProcessHold, executor.LeaseRef) {
	t.Helper()
	root := coreProcessHoldProject(t)
	ctx := t.Context()
	store, err := poolstore.Open(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	session := poolstore.WorkerSession{ProjectRoot: root, WorkerID: "core-worker", SessionInstance: "core-session"}
	if err := store.Register(ctx, poolstore.Registration{
		WorkerSession: session, Target: "local", Engines: []string{"engine"}, Capacity: 1,
	}); err != nil {
		t.Fatal(err)
	}
	run, err := store.BeginAdmission(ctx, poolstore.EnqueueRequest{
		RunID: "core-run", TaskRef: "core-task", AdmissionKey: "core-admission", AdmissionDigest: "core-digest",
		DispatchedAt: time.Now(), Target: "local", RequiredEngine: "engine", Request: []byte("{}"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PublishAdmission(ctx, run.AdmissionRef()); err != nil {
		t.Fatal(err)
	}
	offer, err := store.AcquireNext(ctx, poolstore.AcquireNextRequest{
		WorkerSession: session, OperationKey: "offer", TTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := offer.ExecutionRef(root)
	if err := store.AckExecution(ctx, ref); err != nil {
		t.Fatal(err)
	}
	receipt, err := store.SettleTerminal(ctx, poolstore.TerminalRequest{
		ExecutionRef: ref, Kind: poolstore.TerminalFail, OperationKey: "fail",
		Drain: &executor.DrainEvidence{State: "unknown"},
	})
	if err != nil || !receipt.CapacityHeld {
		t.Fatalf("terminal receipt = %+v, %v", receipt, err)
	}
	holds, err := store.ListProcessHolds(ctx)
	if err != nil || len(holds) != 1 {
		t.Fatalf("holds = %+v, %v", holds, err)
	}
	return holds[0], ref.Binding.Lease
}

func requireCoreProcessHoldLine(t *testing.T, id, state string, revision uint64) {
	t.Helper()
	out, _, err := executeProcessDrainList(t, false)
	if err != nil {
		t.Fatal(err)
	}
	ref := fmt.Sprintf("state=%s hold_id=%s hold_revision=%d ", state, id, revision)
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, ref) && strings.Contains(line, `"provider":"pool"`) {
			return
		}
	}
	t.Fatalf("missing pool hold %q in output:\n%s", ref, out)
}

func TestCoreProcessHoldListedWithReleaseReference(t *testing.T) {
	hold, lease := coreProcessHoldFixture(t)
	requireCoreProcessHoldLine(t, hold.HoldID, "held_unknown", 1)
	out, _, err := executeProcessDrainList(t, true)
	if err != nil {
		t.Fatal(err)
	}
	var listed workerListOutput
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Workers) != 1 {
		t.Fatalf("expected one worker, got %s", out)
	}
	item := listed.Workers[0]
	if item.WorkerID != hold.WorkerID || item.Source != "local" || item.ProcessDrainMode != "hold_v1" || len(item.ProcessDrains) != 1 {
		t.Fatalf("unexpected worker entry: %s", out)
	}
	drain := item.ProcessDrains[0]
	if drain.RunID != hold.RunID || drain.TaskID != hold.TaskRef || drain.LeaseID != worker.LeaseID(lease) ||
		drain.Drain == nil || drain.Drain.State != "unknown" || drain.HeldAt == nil || !drain.HeldAt.Equal(hold.HeldAt) ||
		strings.Contains(out, lease.Token) {
		t.Fatalf("unexpected process drain: %s", out)
	}
}

func TestCoreProcessHoldReleasedThroughCLI(t *testing.T) {
	if os.Getuid() < 0 {
		t.Skip("core release requires an OS uid")
	}
	hold, lease := coreProcessHoldFixture(t)
	tr := &releaseCLITransport{}
	releaseCLIRouter(t, tr)

	invoke := func(operation string) (string, error) {
		t.Helper()
		cmd := newWorkerReleaseHoldCommand()
		var out, diagnostic bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostic)
		cmd.SetArgs([]string{hold.HoldID, "--expected-revision", "1", "--reason", "accept risk", "--request-id", operation, "--json"})
		err := cmd.ExecuteContext(t.Context())
		if got := diagnostic.String(); got != "release operation_id="+operation+"\n" {
			t.Fatalf("unexpected release diagnostic: %q", got)
		}
		return out.String(), err
	}

	out, err := invoke(releaseCLIOperation)
	if err != nil {
		t.Fatalf("release failed: %v, %s", err, out)
	}
	first, err := public.DecodeWorkerReleaseHoldResult([]byte(out))
	if err != nil || first.Replayed || first.Audit.Provider != "pool" ||
		first.Audit.HoldID != hold.HoldID || first.Audit.LeaseID != worker.LeaseID(lease) ||
		first.Audit.ExpectedHoldRevision != 1 || first.Audit.ResultingHoldRevision != 2 ||
		first.Audit.Actor != fmt.Sprintf("uid:%d", os.Getuid()) || first.Audit.ActorSource != "local_os_project_owner" {
		t.Fatalf("unexpected release receipt: %s, %v", out, err)
	}
	requireCoreProcessHoldLine(t, hold.HoldID, "workspace_retained", 2)

	out, err = invoke(uuid.NewString())
	var coded *processHoldCLIError
	if !errors.As(err, &coded) || coded.ExitCode() != 4 || !strings.Contains(out, `"code":"process_hold_conflict"`) {
		t.Fatalf("stale release = %v, %s", err, out)
	}
	out, err = invoke(releaseCLIOperation)
	if err != nil {
		t.Fatalf("replay failed: %v, %s", err, out)
	}
	replay, err := public.DecodeWorkerReleaseHoldResult([]byte(out))
	if err != nil || !replay.Replayed || replay.Audit.AuditID != first.Audit.AuditID {
		t.Fatalf("unexpected replay receipt: %s, %v", out, err)
	}
	if len(tr.captured) != 0 {
		t.Fatal("core releases reached the plugin")
	}
}

func TestCoreProcessHoldListingDoesNotCreateDaemonDB(t *testing.T) {
	root := coreProcessHoldProject(t)
	out, _, err := executeProcessDrainList(t, true)
	if err != nil || strings.TrimSpace(out) != `{"workers":[]}` {
		t.Fatalf("list without daemon database = %s, %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("daemon database should remain absent: %v", err)
	}
}

func TestCoreProcessHoldListingSurfacesStoreReadError(t *testing.T) {
	root := coreProcessHoldProject(t)
	if err := os.MkdirAll(filepath.Join(root, ".weft", "daemon.db"), 0700); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeProcessDrainList(t, true)
	if err == nil || out != "" {
		t.Fatalf("list with unreadable database = %s, %v", out, err)
	}
}

func TestCoreProcessHoldAbsentRoutesReleaseToPlugin(t *testing.T) {
	coreProcessHoldFixture(t)
	tr := &releaseCLITransport{result: json.RawMessage(`{"audit":` + releaseCLIAuditJSON + `,"replayed":false}`)}
	releaseCLIRouter(t, tr)
	out, _, err := invokeReleaseCLI(t, true)
	if err != nil || len(tr.captured) != 1 || tr.captured[0].method != public.MethodWorkerReleaseHold ||
		out != string(tr.result)+"\n" {
		t.Fatalf("plugin fallback = %s, %v, %d requests", out, err, len(tr.captured))
	}
}

// A daemon.db created by another owner, without the pool catalog, lists no core
// holds and is left byte-identical: the listing never initializes the catalog.
func TestCoreProcessHoldListingDoesNotInitializeForeignDaemonDB(t *testing.T) {
	root := coreProcessHoldProject(t)
	path := filepath.Join(root, ".weft", "daemon.db")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `CREATE TABLE other_owner(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := executeProcessDrainList(t, true)
	if err != nil || strings.TrimSpace(out) != `{"workers":[]}` {
		t.Fatalf("list with a foreign daemon database = %s, %v", out, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("listing changed the foreign daemon database: %v", err)
	}
}
