package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
)

// TestReceiptRetentionAccountingRealProvider measures retained evidence, including
// host intents that never obtained provider ownership. Counts are bounds; SQLite
// page/WAL sizes are observations, never an assumed lifetime disk-size guarantee.
func TestReceiptRetentionAccountingRealProvider(t *testing.T) {
	started := time.Now()
	root := characterizationAppIsolation(t)
	provider, store := journalAppProvider(t, root)
	path := filepath.Join(root, ".weft", "daemon.db")
	journal := admissionstore.New(path)
	backend := receiptBackend(provider)
	contract, err := backend.Contract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h, issuedGrants := 0, 0
	intent := func(task, key, namespace string) daemonproto.WorkSessionReserveParams {
		t.Helper()
		params := receiptReserveParams(root, namespace, key)
		params.Begin.TaskID = task
		raw, e := json.Marshal(params)
		if e != nil {
			t.Fatal(e)
		}
		if e = journal.PrepareSession(t.Context(), "retention-direct", "enqueue", key, strings.Repeat("b", 64), raw, time.Now()); e != nil {
			t.Fatal(e)
		}
		h++
		return params
	}
	for i := range 4 {
		intent(fmt.Sprintf("unsent-%d", i), fmt.Sprintf("unsent-prep-%d", i), contract.ProviderNamespace)
	}
	host, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	observe := func(label string) {
		t.Helper()
		hostRows := receiptRetentionRows(t, host, []string{"dispatch_preparations", "dispatch_enqueue_submissions", "dispatch_provider_handles", "dispatch_provider_evidence", "dispatch_enqueue_attempts", "dispatch_admission_recoveries"})
		providerRows := receiptRetentionRows(t, store.DB(), []string{"dispatch_session_reservations", "dispatch_lifecycle_handles", "dispatch_lifecycle_receipts"})
		preparations, candidates, occurrences, invocations := hostRows[0], hostRows[1], hostRows[2], hostRows[4]
		grants := providerRows[0]
		if preparations != h || grants != issuedGrants || grants > preparations || providerRows[2] > 5*candidates || hostRows[3] > 5*candidates || providerRows[1] > occurrences {
			t.Fatalf("retention accounting violated H=%d P=%d C=%d O=%d I=%d host=%v provider=%v", preparations, grants, candidates, occurrences, invocations, hostRows, providerRows)
		}
		receiptCount(t, store.DB(), "SELECT count(*) FROM (SELECT task_id FROM dispatch_lifecycle_handles WHERE owns_task=1 GROUP BY task_id HAVING count(*)>1)", 0)
		t.Logf("retention checkpoint=%s H=%d P=%d C=%d O=%d I=%d host_rows=%v provider_rows=%v host_bytes=%v provider_bytes=%v host_phases=%s provider_states=%s receipt_kinds=%s elapsed_ms=%d", label, preparations, grants, candidates, occurrences, invocations, hostRows, providerRows, receiptRetentionBytes(t, host), receiptRetentionBytes(t, store.DB()), receiptRetentionGroups(t, host, "dispatch_preparations", "phase"), receiptRetentionGroups(t, store.DB(), "dispatch_session_reservations", "state"), receiptRetentionGroups(t, store.DB(), "dispatch_lifecycle_receipts", "effect_kind"), time.Since(started).Milliseconds())
	}
	observe("unsent")
	changed := intent("task", "changed-namespace", "other-namespace")
	if _, err = backend.Reserve(t.Context(), changed); receiptErrorKind(err) != daemonproto.ErrorKindLifecycleNamespace {
		t.Fatal("namespace refusal fixture failed")
	}
	// Intercept Reserve before the provider. Each task has its own durable intent;
	// a transport failure is not counted as a provider grant.
	serviceFor := func(mode string) *dispatch.Service {
		q := mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			if method == hostproto.MethodEnqueue && mode == "before_queue" {
				return nil, context.DeadlineExceeded
			}
			if method == daemonproto.MethodWorkSessionReserve && mode == "before_provider" {
				return nil, context.DeadlineExceeded
			}
			if method == hostproto.MethodEnqueue && mode == "reject" {
				params, e := hostproto.DecodeGuardedEnqueueParams(raw)
				if e != nil {
					return nil, e
				}
				params.AvailableExecutors = nil
				raw, e = json.Marshal(params)
				if e != nil {
					return nil, e
				}
			}
			result, e := provider.HandleComponentRequest(ctx, "daemon", method, raw)
			if e == nil && method == hostproto.MethodEnqueue && mode == "lost_ack" {
				return nil, context.DeadlineExceeded
			}
			return result, e
		}, func() []string { return []string{"engine"} })
		return dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, AdmissionJournal: journal, Enqueuer: q})
	}
	for i := range 2 {
		task := fmt.Sprintf("intercepted-%d", i)
		journalSeedTask(t, store, task)
		_, err = serviceFor("before_provider").PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: task, Workflow: "simple-pipeline", Prompt: "bounded retention input", Executor: "engine", AdmissionKey: task}, dispatch.ConfigSnapshot{})
		if err == nil {
			t.Fatal("pre-provider fault was not reached")
		}
		h++
	}
	observe("no_grants")
	receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_session_reservations", 0)
	// An unpublished grant/release contributes P without C. Exact reserve and
	// release retries must succeed and keep the original receipt/tombstone.
	released := intent("task", "unpublished-release", contract.ProviderNamespace)
	grant, err := backend.Reserve(t.Context(), released)
	if err != nil {
		t.Fatal(err)
	}
	issuedGrants++
	raw, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	if err = journal.RecordReservation(t.Context(), released.PreparationID, raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = journal.RequestPreparationRelease(t.Context(), released.PreparationID, time.Now()); err != nil {
		t.Fatal(err)
	}
	release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: grant.PreparationID, SessionID: grant.SessionID, OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: grant.ProviderNamespace}
	receipt, err := backend.Release(t.Context(), release)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err = journal.RecordPreparationRelease(t.Context(), released.PreparationID, raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		again, e := backend.Release(t.Context(), release)
		if e != nil || again != receipt {
			t.Fatal("release replay changed receipt")
		}
		againGrant, e := backend.Reserve(t.Context(), released)
		if e != nil || againGrant.SessionID != grant.SessionID || againGrant.State != "released" {
			t.Fatal("released reserve replay changed identity")
		}
		if e = journal.RecordPreparationRelease(t.Context(), released.PreparationID, raw, time.Now()); e != nil {
			t.Fatal(e)
		}
	}
	observe("released")
	for _, mode := range []string{"accept", "accept_again", "reject", "lost_ack"} {
		task := "retention-" + mode
		journalSeedTask(t, store, task)
		input := dispatch.EnqueueInput{TaskID: task, Workflow: "simple-pipeline", Prompt: "bounded retention input", Executor: "engine", AdmissionKey: task}
		svc := serviceFor(mode)
		prepared, e := svc.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
		if e != nil {
			t.Fatal(e)
		}
		h++
		issuedGrants++
		out, e := prepared.Submit(t.Context())
		prepared.FinalizeSession(t.Context())
		if mode == "reject" && e == nil || mode == "lost_ack" && e == nil || mode != "reject" && mode != "lost_ack" && e != nil {
			t.Fatalf("workload disposition mismatch for %s", mode)
		}
		if mode == "lost_ack" {
			svc = serviceFor("accept")
			prepared, e = svc.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
			if e != nil {
				t.Fatal(e)
			}
			again, submitErr := prepared.Submit(t.Context())
			prepared.FinalizeSession(t.Context())
			if submitErr != nil || again.RunID != out.RunID {
				t.Fatal("lost acceptance was not reconciled")
			}
		}
		beforeHost := receiptRetentionRows(t, host, []string{"dispatch_preparations", "dispatch_provider_evidence", "dispatch_enqueue_attempts"})
		beforeProvider := receiptRetentionRows(t, store.DB(), []string{"dispatch_session_reservations", "dispatch_lifecycle_receipts"})
		for range 3 {
			prepared, e = svc.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
			if e != nil {
				t.Fatal(e)
			}
			again, submitErr := prepared.Submit(t.Context())
			prepared.FinalizeSession(t.Context())
			if again.RunID != out.RunID || (mode == "reject") != (submitErr != nil) {
				t.Fatal("exact occurrence replay changed disposition or identity")
			}
		}
		afterHost := receiptRetentionRows(t, host, []string{"dispatch_preparations", "dispatch_provider_evidence", "dispatch_enqueue_attempts"})
		afterProvider := receiptRetentionRows(t, store.DB(), []string{"dispatch_session_reservations", "dispatch_lifecycle_receipts"})
		if fmt.Sprint(beforeHost) != fmt.Sprint(afterHost) || fmt.Sprint(beforeProvider) != fmt.Sprint(afterProvider) {
			t.Fatal("exact replay appended retained evidence")
		}
		observe(mode)
	}
	// A distinct busy intent increases H without P. It must not steal the active
	// accepted session or turn a refusal into a grant in the accounting.
	busy := intent("retention-accept", "busy-preparation", contract.ProviderNamespace)
	if _, err = backend.Reserve(t.Context(), busy); receiptErrorKind(err) != daemonproto.ErrorKindSessionReserved {
		t.Fatal("busy workload did not refuse ownership")
	}
	observe("busy")
	journalSeedTask(t, store, "unsent-invocation")
	prepared, err := serviceFor("before_queue").PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "unsent-invocation", Workflow: "simple-pipeline", Prompt: "bounded retention input", Executor: "engine", AdmissionKey: "unsent-invocation"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	h++
	issuedGrants++
	outcome, err := prepared.Submit(t.Context())
	prepared.FinalizeSession(t.Context())
	if err == nil || outcome.SubmissionOutcome != dispatch.SubmissionUnknown {
		t.Fatal("unsent invocation lost its uncertainty")
	}
	observe("unsent_invocation")
	var beginBytes, requestBytes int
	if err = host.QueryRow("SELECT coalesce(sum(length(begin_request)),0) FROM dispatch_preparations").Scan(&beginBytes); err != nil {
		t.Fatal(err)
	}
	if err = host.QueryRow("SELECT coalesce(sum(length(request)),0) FROM dispatch_enqueue_submissions").Scan(&requestBytes); err != nil {
		t.Fatal(err)
	}
	t.Logf("retention input_bytes prompt=%d total_begin=%d total_frozen_queue_request=%d", len("bounded retention input"), beginBytes, requestBytes)
	receiptCount(t, store.DB(), "SELECT count(*) FROM task_queue", 3)
}

func receiptRetentionRows(t *testing.T, db *sql.DB, tables []string) []int {
	t.Helper()
	counts := make([]int, len(tables))
	for i, table := range tables {
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&counts[i]); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}
func receiptRetentionGroups(t *testing.T, db *sql.DB, table, column string) string {
	t.Helper()
	var groups string
	if err := db.QueryRow("SELECT coalesce(group_concat(value||':'||n,','),'') FROM (SELECT " + column + " value,count(*) n FROM " + table + " GROUP BY " + column + " ORDER BY " + column + ")").Scan(&groups); err != nil {
		t.Fatal(err)
	}
	return groups
}
func receiptRetentionBytes(t *testing.T, db *sql.DB) []int64 {
	t.Helper()
	var pages, size, free int64
	for pragma, target := range map[string]*int64{"page_count": &pages, "page_size": &size, "freelist_count": &free} {
		if err := db.QueryRow("PRAGMA " + pragma).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	var path string
	if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	var wal int64
	info, err := os.Stat(path + "-wal")
	if err == nil {
		wal = info.Size()
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return []int64{pages * size, free * size, wal}
}
