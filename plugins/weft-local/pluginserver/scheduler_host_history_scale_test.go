package pluginserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func schedulerRetiredHostHistory(t *testing.T, path string, template daemonproto.SchedulerLeaseParams, negative daemonproto.SchedulerLeaseResult, count int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}() // Commit/rollback may already have resolved it.
	stmt, err := tx.PrepareContext(t.Context(), `INSERT INTO dispatch_scheduler_capacity(reservation_id,provider_namespace,repo_root,producer_id,request_digest,frozen_request,state,revision,settlement,settlement_digest,retired_at) VALUES(?,?,?,?,?,?,'retired',1,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stmt.Close(); err != nil {
			t.Error(err)
		}
	}()
	for i := 0; i < count; i++ {
		p := template
		p.ReservationID = fmt.Sprintf("retired-no-work-%06d", i)
		p.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(p)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		seal := negative
		seal.ReservationID = p.ReservationID
		seal.RequestDigest = p.RequestDigest
		seal.ReceiptID = "seal-" + p.ReservationID
		proof, err := json.Marshal(admissionstore.SchedulerCapacitySettlement{Negative: &seal})
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(proof)
		if _, err := stmt.ExecContext(t.Context(), p.ReservationID, p.ProviderNamespace, p.RepoRoot, p.ProducerID, p.RequestDigest, raw, proof, hex.EncodeToString(digest[:]), timefmt.Format(seal.AcknowledgedAt)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerProducer_HostRetiredHistoryScale(t *testing.T) {
	f := newRedispatchFixture(t)
	h := newSchedulerHostFixture(t, f)
	journal := h.deps.AdmissionJournal
	request := schedulerProducerLeaseRequest(t, f, "no-work-template", "acquire")
	slot, _, err := journal.ReserveSchedulerCapacity(t.Context(), request, 1)
	if err != nil {
		t.Fatal(err)
	}
	negative, err := h.backend(t).AcquireSchedulerLease(t.Context(), request)
	if err != nil || negative.State != "sealed_no_grant" {
		t.Fatalf("no-work history template: %+v %v", negative, err)
	}
	if _, err := journal.RetireSchedulerCapacity(t.Context(), slot, admissionstore.SchedulerCapacitySettlement{Negative: &negative}); err != nil {
		t.Fatal(err)
	}
	const history = 12000
	schedulerRetiredHostHistory(t, filepath.Join(h.root, ".weft", "daemon.db"), request, negative, history)
	unbound := schedulerProducerLeaseRequest(t, f, "unbound-after-history", "acquire")
	if _, _, err := journal.ReserveSchedulerCapacity(t.Context(), unbound, 1); err != nil {
		t.Fatal(err)
	}
	outstanding, err := journal.OutstandingSchedulerCapacity(t.Context(), h.root)
	if err != nil || len(outstanding) != 1 || outstanding[0].Request.ReservationID != unbound.ReservationID || outstanding[0].OccurrenceID != "" {
		t.Fatalf("unbound outstanding discovery: %+v %v", outstanding, err)
	}
	if count, err := journal.CountSchedulerCapacity(t.Context(), h.root); err != nil || count != 1 {
		t.Fatalf("retired no-work counted: %d %v", count, err)
	}
	first := f.createTask(t, "first work after retired host history")
	pass := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		start := time.Now()
		if err := h.producer(t).Pass(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("host history=%d production pass elapsed=%s (diagnostic only)", history, time.Since(start))
	}
	pass()
	resolved, err := journal.ReadSchedulerCapacity(t.Context(), unbound.ReservationID)
	if err != nil || resolved.RetiredAt == nil {
		t.Fatalf("unbound reservation not resolved before new work: %+v %v", resolved, err)
	}
	lease := schedulerReviewComplete(t, f)
	if lease.TaskID != first {
		t.Fatal("wrong first run")
	}
	next := f.createTask(t, "next work after terminal retirement")
	pass()
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending'", next).Scan(&count); err != nil || count != 1 {
		t.Fatalf("terminal capacity not reused: %d %v", count, err)
	}
	if count, err := journal.CountSchedulerCapacity(t.Context(), h.root); err != nil || count != 1 {
		t.Fatalf("outstanding growth not bounded: %d %v", count, err)
	}
}
