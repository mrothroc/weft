package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func capacityRequest(t *testing.T, root, id string) daemonproto.SchedulerLeaseParams {
	t.Helper()
	p := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: id, ProviderNamespace: "provider-a", RepoRoot: root, ProducerID: "producer-a", Window: daemonproto.FrontierWindow{IDs: []string{"scope-a"}}}
	var err error
	p.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func capacityNegative(p daemonproto.SchedulerLeaseParams) daemonproto.SchedulerLeaseResult {
	return daemonproto.SchedulerLeaseResult{Version: 2, ReservationID: p.ReservationID, ProviderNamespace: p.ProviderNamespace, RepoRoot: p.RepoRoot, ProducerID: p.ProducerID, RequestDigest: p.RequestDigest, State: "sealed_no_grant", ReceiptID: "seal-" + p.ReservationID, AcknowledgedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Reason: "resolved_before_grant"}
}
func TestSchedulerProducer_CapacityJournalConcurrentWriters(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	stores := []*Store{New(path), New(path)}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i, id := range []string{"r1", "r2"} {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			<-start
			_, _, err := stores[i].ReserveSchedulerCapacity(ctx, capacityRequest(t, root, id), 1)
			errs <- err
		}(i, id)
	}
	close(start)
	wg.Wait()
	close(errs)
	winners, blocked := 0, 0
	for err := range errs {
		if err == nil {
			winners++
		} else if errors.Is(err, ErrSchedulerCapacity) {
			blocked++
		} else {
			t.Fatal(err)
		}
	}
	if winners != 1 || blocked != 1 {
		t.Fatalf("last slot writers: admitted=%d blocked=%d", winners, blocked)
	}
	count, err := New(path).CountSchedulerCapacity(ctx, root)
	if err != nil || count != 1 {
		t.Fatalf("cold capacity=%d err=%v", count, err)
	}
	if _, _, err := New(path).ReserveSchedulerCapacity(ctx, capacityRequest(t, root, "r3"), 1); !errors.Is(err, ErrSchedulerCapacity) {
		t.Fatalf("cold admission bypassed cap: %v", err)
	}
}
func TestSchedulerProducer_CapacityJournalNegativeRetirement(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store := New(filepath.Join(root, "daemon.db"))
	p := capacityRequest(t, root, "r1")
	r, created, err := store.ReserveSchedulerCapacity(ctx, p, 1)
	if err != nil || !created {
		t.Fatalf("reserve: %+v %v %v", r, created, err)
	}
	replay, created, err := New(store.path).ReserveSchedulerCapacity(ctx, p, 1)
	if err != nil || created || !reflect.DeepEqual(replay, r) {
		t.Fatalf("reserve replay changed: %+v %v %v", replay, created, err)
	}
	if _, err := store.RetireSchedulerCapacity(ctx, r, SchedulerCapacitySettlement{}); err == nil {
		t.Fatal("absence/timeout retired capacity without a receipt")
	}
	wrong := capacityNegative(p)
	wrong.ReservationID = "foreign"
	if _, err := store.RetireSchedulerCapacity(ctx, r, SchedulerCapacitySettlement{Negative: &wrong}); err == nil {
		t.Fatal("foreign negative retired slot")
	}
	negative := capacityNegative(p)
	retired, err := store.RetireSchedulerCapacity(ctx, r, SchedulerCapacitySettlement{Negative: &negative})
	if err != nil {
		t.Fatal(err)
	}
	if retired.RetiredAt == nil {
		t.Fatal("negative seal did not retire slot")
	}
	p2 := capacityRequest(t, root, "r2")
	successor, _, err := store.ReserveSchedulerCapacity(ctx, p2, 1)
	if err != nil {
		t.Fatal("negative slot was not reused", err)
	}
	late, err := store.RetireSchedulerCapacity(ctx, r, SchedulerCapacitySettlement{Negative: &negative})
	if err != nil || !reflect.DeepEqual(late, retired) {
		t.Fatalf("retirement replay changed history: %+v %v", late, err)
	}
	current, err := store.ReadSchedulerCapacity(ctx, p2.ReservationID)
	if err != nil || !reflect.DeepEqual(current, successor) {
		t.Fatalf("old settlement changed successor: %+v %v", current, err)
	}
	if _, _, err := store.ReserveSchedulerCapacity(ctx, p, 2); !errors.Is(err, ErrSchedulerCapacityRetired) {
		t.Fatalf("old R reactivated: %v", err)
	}
}

func capacityGrant(t *testing.T, p daemonproto.SchedulerLeaseParams, occurrence, acquisition string) daemonproto.SchedulerLeaseResult {
	t.Helper()
	key, err := daemonproto.SchedulerAdmissionKey(p.ProviderNamespace, p.RepoRoot, "work-a", occurrence)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	a := daemonproto.SchedulerAcquisition{AcquisitionID: acquisition, TaskID: "work-a", RepoRoot: p.RepoRoot, ProviderNamespace: p.ProviderNamespace, Lease: daemonproto.SchedulerLeaseRef{Token: "token-" + acquisition, Generation: "1"}}
	return daemonproto.SchedulerLeaseResult{Version: 2, ReservationID: p.ReservationID, ProviderNamespace: p.ProviderNamespace, RepoRoot: p.RepoRoot, ProducerID: p.ProducerID, RequestDigest: p.RequestDigest, State: "granted", ReceiptID: "grant-" + p.ReservationID, AcknowledgedAt: at, OccurrenceID: occurrence, AdmissionKey: key, GrantState: "ready", Grant: &daemonproto.SchedulerWorkLease{Version: 1, Acquisition: a, LeaseToken: a.Lease.Token, Item: daemonproto.WorkItem{Key: "work-a", Kind: "widget", Payload: []byte(`{"color":"blue"}`)}, ExpiresAt: at.Add(time.Minute), Attempt: 1}}
}
func TestSchedulerProducer_CapacityJournalRetiredReentry(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store := New(filepath.Join(root, "daemon.db"))
	first := capacityRequest(t, root, "r1")
	r1, _, err := store.ReserveSchedulerCapacity(ctx, first, 1)
	if err != nil {
		t.Fatal(err)
	}
	grant := capacityGrant(t, first, "occurrence-a", "acquisition-a")
	r1, err = store.AttachSchedulerOccurrence(ctx, r1, "scope-a", grant)
	if err != nil {
		t.Fatal(err)
	}
	release := daemonproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: grant.Grant.Acquisition, Operation: daemonproto.MethodSchedulerNack, Result: "revoked"}
	proof := SchedulerCapacitySettlement{Released: &release}
	history, err := store.RetireSchedulerCapacity(ctx, r1, proof)
	if err != nil {
		t.Fatal(err)
	}
	b := capacityRequest(t, root, "r-b")
	rb, _, err := store.ReserveSchedulerCapacity(ctx, b, 1)
	if err != nil {
		t.Fatal(err)
	}
	second := capacityRequest(t, root, "r2")
	if _, _, err := New(store.path).ReserveSchedulerCapacity(ctx, second, 1); !errors.Is(err, ErrSchedulerCapacity) {
		t.Fatalf("retired O borrowed capacity from B: %v", err)
	}
	if _, err := store.ReadSchedulerCapacity(ctx, second.ReservationID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("blocked reserve inserted R2: %v", err)
	}
	sealed := capacityNegative(b)
	if _, err := store.RetireSchedulerCapacity(ctx, rb, SchedulerCapacitySettlement{Negative: &sealed}); err != nil {
		t.Fatal(err)
	}
	r2, _, err := New(store.path).ReserveSchedulerCapacity(ctx, second, 1)
	if err != nil {
		t.Fatal(err)
	}
	grant2 := capacityGrant(t, second, "occurrence-a", "acquisition-b")
	r2, err = store.AttachSchedulerOccurrence(ctx, r2, "scope-a", grant2)
	if err != nil {
		t.Fatalf("retained history blocked active-only attachment: %v", err)
	}
	if got, err := store.RetireSchedulerCapacity(ctx, r1, proof); err != nil || !reflect.DeepEqual(got, history) {
		t.Fatalf("late R1 settlement changed its history: %+v %v", got, err)
	}
	if got, err := store.ReadSchedulerCapacity(ctx, second.ReservationID); err != nil || !reflect.DeepEqual(got, r2) {
		t.Fatalf("late R1 settlement retired R2: %+v %v", got, err)
	}
	if _, err := store.AttachSchedulerOccurrence(ctx, r1, "scope-a", grant); !errors.Is(err, ErrSchedulerCapacityFence) {
		t.Fatalf("retired R1 reattached: %v", err)
	}
	if err := store.immediate(ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, "UPDATE dispatch_scheduler_capacity SET occurrence_id=NULL WHERE reservation_id=?", first.ReservationID)
		return err
	}); err == nil {
		t.Fatal("retired history was mutable")
	}
	if count, err := store.CountSchedulerCapacity(ctx, root); err != nil || count != 1 {
		t.Fatalf("active capacity=%d err=%v", count, err)
	}
}

func TestSchedulerProducer_CapacityJournalSchemaRefusesLostEvidence(t *testing.T) {
	for _, tamper := range []string{"future_marker", "missing_table", "missing_index", "missing_outstanding_index", "missing_trigger"} {
		t.Run(tamper, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			s := New(filepath.Join(root, "daemon.db"))
			if _, _, err := s.ReserveSchedulerCapacity(ctx, capacityRequest(t, root, "retained"), 1); err != nil {
				t.Fatal(err)
			}
			if err := s.immediate(ctx, func(c *sql.Conn) error {
				statement := "INSERT INTO _dispatch_admission_meta(key,value) VALUES('scheduler_capacity_schema_version','future') ON CONFLICT(key) DO UPDATE SET value='future'"
				if tamper == "missing_table" {
					statement = "DROP TABLE dispatch_scheduler_capacity"
				}
				if tamper == "missing_index" {
					statement = "DROP INDEX dispatch_scheduler_capacity_active_occurrence"
				}
				if tamper == "missing_outstanding_index" {
					statement = "DROP INDEX dispatch_scheduler_capacity_outstanding"
				}
				if tamper == "missing_trigger" {
					statement = "DROP TRIGGER dispatch_scheduler_capacity_retired_immutable"
				}
				_, err := c.ExecContext(ctx, statement)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := New(s.path).CountSchedulerCapacity(ctx, root); err == nil {
				t.Fatal("uninterpretable capacity evidence was silently reset")
			}
			if _, _, err := New(s.path).ReserveSchedulerCapacity(ctx, capacityRequest(t, root, "unsafe-successor"), 1); err == nil {
				t.Fatal("new quota minted after capacity evidence loss")
			}
		})
	}
}

func TestSchedulerProducer_CapacityJournalWindowCanonical(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s := New(filepath.Join(root, "daemon.db"))
	request := capacityRequest(t, root, "empty-window")
	request.Window.IDs = []string{}
	var err error
	request.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := s.ReserveSchedulerCapacity(ctx, request, 1)
	if err != nil {
		t.Fatal(err)
	}
	again, created, err := New(s.path).ReserveSchedulerCapacity(ctx, request, 1)
	if err != nil || created || !reflect.DeepEqual(first, again) {
		t.Fatalf("same empty-window wire intent did not replay: %+v %v %v", again, created, err)
	}
}
