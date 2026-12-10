//go:build unix

package dispatchdeadline

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	fixture "wefthq.dev/weft/test/e2e/internal/dispatchdeadlinefixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestDispatchDeadlineChain(t *testing.T) {
	artifacts := fixture.Build(t)
	t.Run("pool_expiry_and_held_session", func(t *testing.T) {
		f := fixture.New(t, artifacts, "pool", "enqueue", false)
		f.StartDriver(t)
		result, request := expire(t, f, "dispatch_pool", "expired-pool")
		// The channel remains cancellable while the relay has stopped draining.
		var lookup fixture.DriverResult
		f.Call(t, f.Driver, "lookup", "", &lookup, 5*time.Second)
		if !lookup.Deadline || lookup.Elapsed > int64(5*time.Second) {
			t.Fatalf("(2) follow-on cancellation: %+v", lookup)
		}
		release(t, f, request)
		queueCount(t, f, 0)
		held(t, f, result.RunID)
		var second fixture.DriverResult
		f.Call(t, f.Driver, "dispatch_pool", "fresh-key-same-task", &second, 7*time.Second)
		if second.Deadline || second.ErrorKind != "session_reserved" {
			t.Fatalf("(4) held session accepted new work or wrong refusal: %+v", second)
		}
		held(t, f, result.RunID)
		f.Close(t)
		queueCount(t, f, 0)
		held(t, f, result.RunID)
		trace(t, f, request)
	})
	t.Run("adhoc_expiry_has_no_effects", func(t *testing.T) {
		f := fixture.New(t, artifacts, "adhoc", "task_adhoc_contract", false)
		f.StartDriver(t)
		_, request := expire(t, f, "dispatch_adhoc", "expired-adhoc")
		// Release, refusal, resume, and the same-instance barrier precede absence.
		release(t, f, request)
		f.Close(t)
		zeroTables(t, f.Config.DB, []string{"work_sessions", "adhoc_effect_consumptions", "adhoc_task_guards"})
		zeroTables(t, filepath.Join(f.Config.Root, ".weft", "daemon.db"), []string{"adhoc_grants", "adhoc_task_bindings", "adhoc_operations"})
		if _, err := os.Stat(f.Config.EngineWitness); !os.IsNotExist(err) {
			t.Fatalf("(5) unexpected engine witness: %v", err)
		}
		roster, err := fixture.ReadEvents(f.Config.Roster)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range roster {
			if event.Kind == "engine" {
				t.Errorf("(5) engine launched before witness completion: %+v", event)
			}
		}
		for _, event := range f.Events(t) {
			if event.Kind == "engine_started" || isEffect(event.Method) {
				t.Errorf("(5) unexpected engine/effect observation: %+v", event)
			}
		}
		trace(t, f, request)
	})
	t.Run("pool_forwarding_control", func(t *testing.T) {
		f := fixture.New(t, artifacts, "pool", "", false)
		f.StartDriver(t)
		var result fixture.DriverResult
		f.Call(t, f.Driver, "dispatch_pool", "forwarded-pool", &result, 15*time.Second)
		if result.Error != "" || result.RunID == "" || result.Submission != "accepted" {
			t.Fatalf("(6) forwarding dispatch: %+v", result)
		}
		queueCount(t, f, 1)
		f.Close(t)
		queueCount(t, f, 1)
	})
	t.Run("adhoc_forwarding_control", func(t *testing.T) {
		f := fixture.New(t, artifacts, "adhoc", "", false)
		f.StartDriver(t)
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
		defer cancel()
		type completed struct {
			result fixture.DriverResult
			err    error
		}
		done := make(chan completed, 1)
		go func() {
			var result fixture.DriverResult
			err := f.Driver.Call(ctx, "dispatch_adhoc", "forwarded-adhoc", &result)
			done <- completed{result, err}
		}()
		f.Call(t, f.Engine, "ready", "", nil, 20*time.Second)
		witness := f.Witness(t)
		if witness.PID <= 1 || witness.CWD == f.Config.Root || witness.Prompt == "" {
			t.Fatalf("invalid managed-engine witness: %+v", witness)
		}
		// Admission receipts alone do not establish execution or terminal drain.
		for _, kind := range []string{"reserve", "activate"} {
			confirmedReceipt(t, f, kind, "")
		}
		f.Call(t, f.Engine, "stop", "", nil, 3*time.Second)
		var completedResult completed
		select {
		case completedResult = <-done:
		case <-ctx.Done():
			t.Fatalf("ad hoc control did not return: %v", ctx.Err())
		}
		result := completedResult.result
		if completedResult.err != nil || result.Error != "" || !result.TerminalConfirmed || result.RunID == "" || result.Result == nil {
			t.Fatalf("ad hoc completion: result=%+v rpc=%v", result, completedResult.err)
		}
		witness = f.Witness(t)
		if witness.Head == "" || result.Result.HeadCommit != witness.Head || result.Result.RefName == "" || result.Result.BaseCommit == witness.Head {
			t.Fatalf("retained result=%+v engine=%+v", result.Result, witness)
		}
		ref := strings.TrimSpace(f.Run(t, "git", "rev-parse", result.Result.RefName))
		if ref != witness.Head {
			t.Fatalf("retained ref resolves to %q, want %q", ref, witness.Head)
		}
		marker := f.Run(t, "git", "show", ref+":deadline-result.txt")
		if marker != "deadline fixture committed result\n" {
			t.Fatalf("retained marker=%q", marker)
		}
		for _, kind := range []string{"reserve", "activate", "release"} {
			confirmedReceipt(t, f, kind, result.RunID)
		}
		f.Close(t)
		confirmedReceipt(t, f, "release", result.RunID)
	})
}

func expire(t *testing.T, f *fixture.Fixture, op, key string) (fixture.DriverResult, transport.Request) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	type completed struct {
		result fixture.DriverResult
		err    error
	}
	done := make(chan completed, 1)
	go func() {
		var result fixture.DriverResult
		err := f.Driver.Call(ctx, op, key, &result)
		done <- completed{result, err}
	}()
	var request transport.Request
	f.Call(t, f.Relay, "held", "", &request, 7*time.Second)
	var result fixture.DriverResult
	select {
	case completion := <-done:
		if completion.err != nil {
			t.Fatalf("(1)/(5) dispatch RPC: %v", completion.err)
		}
		result = completion.result
	case <-ctx.Done():
		t.Fatalf("(1)/(5) shared preparation deadline did not unwind dispatch: %v", ctx.Err())
	}
	if result.Error == "" || !result.Deadline || result.Elapsed > int64(7*time.Second) {
		t.Fatalf("(1)/(5) preparation deadline: %+v", result)
	}
	if request.RequestID == "" || request.Deadline == "" {
		t.Fatalf("missing deadline/correlation on held request: %+v", request)
	}
	f.Call(t, f.Relay, "returned", "", nil, time.Second)
	return result, request
}

func release(t *testing.T, f *fixture.Fixture, request transport.Request) {
	t.Helper()
	f.Call(t, f.Relay, "release", "", nil, time.Second)
	var response transport.Response
	f.Call(t, f.Relay, "reply", "", &response, 5*time.Second)
	if response.RequestID != request.RequestID || response.Error == nil || response.Error.Code != transport.ProtocolCodeTimeout || !strings.Contains(response.Error.Message, "exceeded its deadline") {
		t.Fatalf("(3)/(5) correlated expired-deadline refusal: %+v", response)
	}
	f.Call(t, f.Relay, "resume", "", nil, time.Second)
	var lookup fixture.DriverResult
	f.Call(t, f.Driver, "lookup", "", &lookup, 5*time.Second)
	if lookup.Error != "" || !lookup.Found {
		t.Fatalf("same-instance round-trip barrier failed: %+v", lookup)
	}
}

func queueCount(t *testing.T, f *fixture.Fixture, want int) {
	t.Helper()
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.Config.DB)
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue WHERE task_id=?", f.Config.Task).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("(3)/(6) task_queue count=%d want %d", count, want)
	}
}

func held(t *testing.T, f *fixture.Fixture, run string) {
	t.Helper()
	if run == "" {
		t.Fatal("(4) missing unknown run ID")
	}
	host := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(f.Config.Root, ".weft", "daemon.db"))
	defer func() { _ = host.Close() }()
	var attempts int
	if err := host.QueryRowContext(t.Context(), "SELECT count(*) FROM dispatch_enqueue_attempts WHERE run_id=? AND outcome='unknown'", run).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("(4) unknown attempts=%d", attempts)
	}
	var session string
	var raw []byte
	if err := host.QueryRowContext(t.Context(), "SELECT session_ref,state FROM dispatch_enqueue_submissions WHERE run_id=?", run).Scan(&session, &raw); err != nil {
		t.Fatal(err)
	}
	var state struct {
		Outcome  string
		Sealed   bool
		Provider struct{ AcceptedReceipt json.RawMessage }
		Effects  map[string]struct{ State string }
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if session == "" || state.Outcome != "unknown" || state.Sealed || len(state.Provider.AcceptedReceipt) > 0 && string(state.Provider.AcceptedReceipt) != "null" || state.Effects["abandon"].State == "ack" {
		t.Fatalf("(4) submission is not held unknown: session=%q state=%s", session, raw)
	}
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.Config.DB)
	defer func() { _ = db.Close() }()
	var reservation, reservationRun, id, status string
	var ended sql.NullString
	if err := db.QueryRowContext(t.Context(), `SELECT r.state,r.run_id,w.id,w.status,w.ended_at FROM dispatch_session_reservations r JOIN work_sessions w ON w.id=r.session_id WHERE r.task_id=? AND r.repo_root=?`, f.Config.Task, f.Config.Root).Scan(&reservation, &reservationRun, &id, &status, &ended); err != nil {
		t.Fatal(err)
	}
	if reservation != "bound" || reservationRun != run || id != session || status != "active" || ended.Valid {
		t.Fatalf("(4) reservation=%s run=%s session=%s status=%s ended=%v", reservation, reservationRun, id, status, ended)
	}
	var sessions, reservations int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM work_sessions WHERE task_id=?", f.Config.Task).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM dispatch_session_reservations WHERE task_id=?", f.Config.Task).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 || reservations != 1 {
		t.Fatalf("(4) duplicate session/reservation: %d/%d", sessions, reservations)
	}
}

func zeroTables(t *testing.T, path string, tables []string) {
	t.Helper()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return
	} else if err != nil {
		t.Fatal(err)
	}
	db := e2eutil.OpenCapstoneDBReadOnly(t, path)
	defer func() { _ = db.Close() }()
	for _, table := range tables {
		var exists, count int
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name=?", table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists == 0 {
			continue
		}
		// Table names are a closed list owned by this test.
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("(5) %s contains %d rows", table, count)
		}
	}
}

func confirmedReceipt(t *testing.T, f *fixture.Fixture, kind, run string) {
	t.Helper()
	host := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(f.Config.Root, ".weft", "daemon.db"))
	defer func() { _ = host.Close() }()
	var operation, binding, observedRun string
	var receipt []byte
	if err := host.QueryRowContext(t.Context(), `SELECT o.operation_id,b.binding_id,o.run_id,o.receipt FROM adhoc_operations o JOIN adhoc_task_bindings b ON b.lease_token=o.lease_token WHERE o.kind=? AND o.state='confirmed'`, kind).Scan(&operation, &binding, &observedRun, &receipt); err != nil {
		t.Fatalf("confirmed %s operation: %v", kind, err)
	}
	if len(receipt) == 0 || observedRun == "" || run != "" && observedRun != run {
		t.Fatalf("uncorrelated %s receipt run=%q expected=%q receipt=%s", kind, observedRun, run, receipt)
	}
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.Config.DB)
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM adhoc_effect_consumptions WHERE operation_id=? AND binding_id=? AND effect_kind=? AND outcome='receipt' AND effect_phase<>'refused'`, operation, binding, kind).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("provider %s receipt count=%d operation=%s binding=%s", kind, count, operation, binding)
	}
}

func isEffect(method string) bool {
	return strings.HasPrefix(method, "task_adhoc_") && method != "task_adhoc_contract" && method != "task_adhoc_attach" && method != "task_adhoc_scope"
}

func trace(t *testing.T, f *fixture.Fixture, request transport.Request) {
	t.Helper()
	var returned, released bool
	var handshakes, forwards int
	for _, event := range f.Events(t) {
		if event.Kind == "handshake_done" {
			handshakes++
		}
		if event.Kind == "host_call_returned" {
			returned = true
		}
		if event.Direction == "relay_to_plugin" && returned && !released && event.Kind != "released" {
			t.Errorf("(2) relay forwarded before explicit release: %+v", event)
		}
		if event.RequestID == request.RequestID && event.Direction == "relay_to_plugin" {
			forwards++
			if event.Kind != "released" {
				t.Errorf("original request was replayed: %+v", event)
			}
		}
		if event.Kind == "released" {
			released = true
		}
	}
	if handshakes != 1 || !returned || !released || forwards != 1 {
		t.Fatalf("trace handshake=%d returned=%v released=%v forwards=%d", handshakes, returned, released, forwards)
	}
}
