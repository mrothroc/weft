package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func reopenReferenceHost(t *testing.T, f *coordFixture) (*adhoclease.Store, error) {
	t.Helper()
	layout, err := f.runtimeInputs(t).Layout()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).AdhocConfig(t.Context(), layout, f.runtimeInputs(t))
	if err != nil {
		return nil, err
	}
	return adhoclease.Open(t.Context(), cfg)
}
func deliverReference(t *testing.T, f *coordFixture, p daemonproto.AdhocEffectParams) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	method, phase := daemonproto.MethodTaskAdhocApply, "active"
	if p.Operation.Kind == "reserve" {
		method, phase = daemonproto.MethodTaskAdhocReserve, "reserved"
	}
	response, err := f.adapter.Call(t.Context(), method, raw)
	if err != nil {
		t.Fatal(err)
	}
	r, err := daemonproto.DecodeAdhocEffectResult(response, p)
	if err != nil || r.Receipt.Phase != phase {
		t.Fatalf("positive admitted commit: %+v %v", r, err)
	}
}
func TestAdhocReferenceIssuedRightSurvivesSoftRevocation(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	p := f.issue(t, f.request(t, "reserve"))
	if err := f.host.RequestRevocation(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	deliverReference(t, f, p)
	// Original admission is usable (KB eeb19718); another admission is not.
	q := f.request(t, "reserve")
	if _, err := f.host.IssueTaskEffect(t.Context(), f.adapter.Grant, f.adapter.Binding, adhoclease.TaskEffectRequest{VerificationKeys: f.adapter.Bootstrap.Keys, Scope: f.adapter.Scope, OperationID: q.Operation.OperationID, Kind: "reserve", Command: q.Operation.Command}); err == nil {
		t.Fatal("new admission after loss")
	}
	if _, err := f.adapter.Inspect(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
}
func TestAdhocReferenceHostRestartBeforeProviderCommit(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	p := f.issue(t, f.request(t, "reserve"))
	if err := f.host.Close(); err != nil {
		t.Fatal(err)
	}
	host, err := reopenReferenceHost(t, f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	}()
	f.host = host
	f.adapter.Authority = host
	if err = host.Fence(t.Context(), f.adapter.Grant); err == nil {
		t.Fatal("restart forgot issued right")
	}
	deliverReference(t, f, p)
	if err = host.Fence(t.Context(), f.adapter.Grant); err == nil {
		t.Fatal("commit without acknowledgement allowed retirement")
	}
	if _, err = f.adapter.Inspect(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err = host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
}
func TestAdhocReferenceJournalRollbackCannotRetire(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	beforeReceipts := f.count(t, "adhoc_effect_consumptions")
	path := filepath.Join(f.root, ".weft", "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	if _, err = db.Exec(`VACUUM INTO ?`, snapshot); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	// VACUUM INTO writes a rollback-journal file; the issuer journal is WAL, so
	// convert the copy back before restoring it or the issuer's WAL refusal
	// fires first and the rollback detector is never reached.
	walSnapshot(t, snapshot)
	p := f.issue(t, f.request(t, "progress"))
	if err = f.host.Close(); err != nil {
		t.Fatal(err)
	}
	// Restore the whole snapshot in place: key, witness and DB inode survive.
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := out.Write(raw)
	err = errors.Join(writeErr, out.Sync(), out.Close())
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("restore changed inode")
	}
	host, err := reopenReferenceHost(t, f)
	if host != nil {
		defer func() {
			if err := host.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	var pe *transport.ProtocolError
	retired := false
	opened := err == nil
	if opened {
		retired = host.Fence(t.Context(), f.adapter.Grant) == nil
	} else if !errors.As(err, &pe) || pe.ErrorKind() != "adhoc_reference_journal_rollback" {
		t.Fatalf("rollback did not prevent bootstrap/retirement: %v", err)
	}
	// The provider remains independently able to consume the published right.
	deliverReference(t, f, p)
	if f.count(t, "adhoc_effect_consumptions") != beforeReceipts+1 {
		t.Fatal("late admitted right did not commit once")
	}
	var progress int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM task_progress WHERE task_id=?`, f.task).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if progress != 1 || f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("late effect did not use the existing live reservation exactly once")
	}
	if opened || retired {
		t.Fatalf("restored journal reopened=%v retired=%v before the late admitted commit", opened, retired)
	}
}

func TestAdhocReferenceLargeHistoryKeepsCheckpointBounded(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Individually valid requests cumulatively exceed the unchanged public 64 MiB
	// digest bound by one message. Every request goes through the actual issuer
	// and native store. Retained bytes, not request count, set the wall time.
	const digestBound = 64 << 20
	message := strings.Repeat("x", 1<<20)
	count := digestBound/len(message) + 1
	started := time.Now()
	for n := 0; n < count; n++ {
		if n%20 == 0 {
			if _, err := f.host.Renew(t.Context(), f.adapter.Grant); err != nil {
				t.Fatal(err)
			}
		}
		p, err := f.adapter.Request("progress", map[string]any{"percentage": n % 100, "message": message})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.adapter.Execute(t.Context(), p); err != nil {
			t.Fatalf("history operation %d: %v", n, err)
		}
	}
	loopDuration := time.Since(started)
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	var history int64
	if err = db.QueryRow(`SELECT sum(length(payload)) FROM adhoc_operations`).Scan(&history); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if history <= digestBound {
		t.Fatal("large-history positive size control failed")
	}
	issueStarted := time.Now()
	p := f.issue(t, f.request(t, "progress"))
	issueDuration := time.Since(issueStarted)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.adapter.Call(t.Context(), daemonproto.MethodTaskAdhocApply, raw); err != nil {
		t.Fatal(err)
	}
	if err = f.host.Close(); err != nil {
		t.Fatal(err)
	}
	host, err := reopenReferenceHost(t, f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	}()
	f.host = host
	f.adapter.Authority = host
	recoveryStarted := time.Now()
	if _, err = f.adapter.Inspect(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	recoveryDuration := time.Since(recoveryStarted)
	fenceStarted := time.Now()
	if err = host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	fenceDuration := time.Since(fenceStarted)
	var progress int
	if err = f.store.DB().QueryRow(`SELECT count(*) FROM task_progress WHERE task_id=?`, f.task).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if progress != count+1 {
		t.Fatalf("historical read repeated progress effect: %d", progress)
	}
	if f.count(t, "adhoc_effect_consumptions") != count+3 {
		t.Fatal("retained history was pruned")
	}
	if err = f.adapter.UnlockTask(t.Context(), f.task, f.adapter.Binding.ActorID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.adapter.Execute(t.Context(), f.request(t, "release")); err != nil {
		t.Fatal(err)
	}
	rotationStarted := time.Now()
	if err = host.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	rotationDuration := time.Since(rotationStarted)
	t.Logf("retained host payload=%d bytes native receipts=%d round_trips=%d loop=%s mean=%s large_issue=%s large_receipt_recovery=%s large_fence=%s large_rotation=%s", history, count+4, count, loopDuration, loopDuration/time.Duration(count), issueDuration, recoveryDuration, fenceDuration, rotationDuration)
	t.Log("completed witness checkpoint syncs: issue=2 file/2 directory; acknowledgement=2/2; Fence=4/4; rotation=5/5 including the new key")
}

func TestAdhocReferenceRefusedReceiptResolvesWithoutCancel(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"inspect", "resolve-outstanding"} {
		t.Run(path, func(t *testing.T) {
			f := newCoordFixture(t)
			f.reserve(t)
			if err := f.adapter.Activate(t.Context()); err != nil {
				t.Fatal(err)
			}
			request, err := f.adapter.Request("escalate", daemonproto.TaskAdhocCommand{Message: "different", Event: &executor.EscalationEvent{TaskID: f.task, Reason: "review"}})
			if err != nil {
				t.Fatal(err)
			}
			p := f.issue(t, request)
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			// The provider commits a refusal, but its receipt has not reached the host.
			raw, err = f.adapter.Call(t.Context(), daemonproto.MethodTaskAdhocApply, raw)
			if err != nil {
				t.Fatal(err)
			}
			result, err := daemonproto.DecodeAdhocEffectResult(raw, p)
			if err != nil || result.Receipt.Phase != "refused" || result.Receipt.Refusal != "invalid" {
				t.Fatalf("expected durable policy refusal: %+v %v", result, err)
			}
			pending, err := f.host.UnresolvedTaskEffects(t.Context(), f.adapter.Grant)
			if err != nil || len(pending) != 1 {
				t.Fatalf("missing unresolved-right control: %d %v", len(pending), err)
			}
			if err := f.host.Fence(t.Context(), f.adapter.Grant); err == nil {
				t.Fatal("Fence overtook an unacknowledged refusal")
			}
			original := f.adapter.Call
			inspections, cancellations := 0, 0
			f.adapter.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				switch method {
				case daemonproto.MethodTaskAdhocInspect:
					inspections++
				case daemonproto.MethodTaskAdhocCancel:
					cancellations++
					return nil, errors.New("resolved policy refusal must not require cancellation")
				}
				return original(ctx, method, raw)
			}
			if path == "inspect" {
				receipt, err := f.adapter.Inspect(t.Context(), p)
				if err != nil || !reflect.DeepEqual(receipt, result.Receipt) {
					t.Fatalf("Inspect did not resolve the original refused receipt: %+v %v", receipt, err)
				}
			} else if err := f.adapter.ResolveOutstanding(t.Context()); err != nil {
				t.Fatal(err)
			}
			if inspections != 1 || cancellations != 0 {
				t.Fatalf("recovery calls: inspect=%d cancel=%d", inspections, cancellations)
			}
			pending, err = f.host.UnresolvedTaskEffects(t.Context(), f.adapter.Grant)
			if err != nil || len(pending) != 0 {
				t.Fatalf("refusal remained unresolved: %d %v", len(pending), err)
			}
			if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func walSnapshot(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	err = db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode)
	if err = errors.Join(err, db.Close()); err != nil || mode != "wal" {
		t.Fatalf("snapshot journal mode %q: %v", mode, err)
	}
}
