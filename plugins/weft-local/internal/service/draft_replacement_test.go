package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
	designs "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

type draftRun struct {
	issuer     *conformancetest.AdhocIssuer
	coord      *service.AdhocTaskCoordinator
	scope      daemonproto.AdhocEffectScope
	actor      string
	failReason string
}

func (d draftRun) request(t *testing.T, kind string, r *executor.ArtifactRequest) daemonproto.AdhocEffectParams {
	t.Helper()
	op := d.issuer.Operation(d.scope, kind, d.actor+"-"+kind)
	op.ActorID = d.actor
	op.BindingID += d.actor
	op.ReservationID += d.actor
	op.Run.RunID += d.actor
	op.ExecutionID += d.actor
	cmd := daemonproto.TaskAdhocCommand{Artifact: r}
	if kind == "fail" {
		cmd.Message = "review failed"
		if d.failReason != "" {
			cmd.Message = d.failReason
		}
	}
	if r != nil {
		op.OperationID += r.Phase
		if r.Hook.Handler == "" {
			r.Version = 1
			r.Hook = process.ArtifactHook{Version: 1, Handler: "design.store_review"}
			r.Binding = executor.ArtifactBinding{Actor: d.actor, TaskRef: d.scope.TaskRef, RunID: op.Run.RunID, Attempt: 1, Generation: "1", Stage: "needs_design", Visit: 1, WorkflowDigest: "sha"}
			executor.SealArtifactRequest(r)
		}
	}
	var err error
	op.Command, err = json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	return d.issuer.Sign(t, op)
}

func (d draftRun) apply(t *testing.T, kind string, r *executor.ArtifactRequest) *executor.ArtifactAck {
	t.Helper()
	p := d.request(t, kind, r)
	result, err := d.coord.Apply(t.Context(), p)
	if err != nil || result.Receipt.Refusal != "" {
		t.Fatalf("%s: %v %+v", p.Operation.OperationID, err, result.Receipt.Refusal)
	}
	return result.Receipt.Artifact
}

func (d draftRun) start(t *testing.T) {
	t.Helper()
	sqlitetest.ForceTaskStatus(t, d.coord.Store.(*sqlite.SQLiteStore), d.scope.TaskRef, "needs_design", "")
	d.apply(t, "reserve", nil)
	d.apply(t, "activate", nil)
}

func (d draftRun) publish(t *testing.T) *executor.ArtifactAck {
	t.Helper()
	a := d.apply(t, "artifact", &executor.ArtifactRequest{Phase: "prepare"})
	return d.apply(t, "artifact", d.publication(a.Revision))
}

func (d draftRun) publication(revision string) *executor.ArtifactRequest {
	r := executor.ArtifactRequest{Phase: "publish", ExpectedRevision: revision}
	for _, name := range designs.RequiredSections() {
		r.Files = append(r.Files, executor.ArtifactFile{Name: name, Path: ".weft/artifacts/" + name + ".md", Content: []byte(d.actor + " detailed reasoning and objective verification for " + name + ". Security boundaries and tests are explicit.")})
	}
	return &r
}

func releasedDraft(t *testing.T) (draftRun, *executor.ArtifactAck) {
	t.Helper()
	i := conformancetest.NewAdhocIssuer(t)
	f, c := nativeAdhocFixture(t, i)
	d := draftRun{issuer: i, coord: c, scope: f.Scope, actor: "first"}
	d.start(t)
	old := d.publish(t)
	d.apply(t, "fail", nil)
	d.apply(t, "release", nil)
	task, err := c.Store.GetTask(t.Context(), d.scope.TaskRef)
	if err != nil || task.Status != model.TaskStatusBlocked || task.LockedBy != "" || task.ClaimedBy != "" {
		t.Fatal(task, err)
	}
	return d, old
}

func failedDraft(t *testing.T) (draftRun, *executor.ArtifactAck) {
	t.Helper()
	d, old := releasedDraft(t)
	d.actor = "second"
	d.start(t)
	return d, old
}

func TestDraftReplacementFailedRunReachesReview(t *testing.T) {
	d, old := failedDraft(t)
	a := d.publish(t)
	task, err := d.coord.Store.GetTask(t.Context(), d.scope.TaskRef)
	if err != nil || task.Status != model.TaskStatusDesignReady || a.Receipt == "" || a.Receipt == old.Receipt {
		t.Fatal(task, a, err)
	}
	current, err := d.coord.Store.GetDesignByTaskID(t.Context(), task.ID)
	if err != nil || current.Author != d.actor || current.ID == old.StoredRef || current.ID != a.StoredRef {
		t.Fatal(current, err)
	}
}

func TestDraftReplacementPreservesHistory(t *testing.T) {
	d, a := failedDraft(t)
	s := d.coord.Store
	before, err := s.GetDesign(t.Context(), a.StoredRef)
	if err != nil {
		t.Fatal(err)
	}
	review, err := s.GetReviewResult(t.Context(), a.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	d.publish(t)
	after, err := s.GetDesign(t.Context(), a.StoredRef)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal(after, err)
	}
	content := "overwrite"
	if _, err = s.UpdateDesign(t.Context(), a.StoredRef, model.UpdateDesign{Content: &content}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("update retired design: %v", err)
	}
	if err = s.DeleteDesign(t.Context(), a.StoredRef); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("delete retired design: %v", err)
	}
	listed, err := s.ListDesigns(t.Context(), storage.DesignFilter{TaskID: d.scope.TaskRef})
	if err != nil || len(listed) != 1 || listed[0].ID == a.StoredRef {
		t.Fatal(listed, err)
	}
	retained, err := s.GetReviewResult(t.Context(), a.Receipt)
	if err != nil || !reflect.DeepEqual(review, retained) {
		t.Fatal(retained, err)
	}
}

// Ad hoc admission grants only one active guard. Race both actors at the
// hook boundary with their own identities, including the competing claimant
// who cannot present the active guard.
type competingPrepare struct {
	store   storage.Store
	barrier *sync.WaitGroup
}

func (competingPrepare) Contract(context.Context) error { return nil }

func (h competingPrepare) Invoke(ctx context.Context, r executor.ArtifactRequest) (ack executor.ArtifactAck, err error) {
	h.barrier.Done()
	h.barrier.Wait()
	ctx = sqlite.AdhocMutationContext(ctx, "fixture-binding"+r.Binding.Actor)
	err = h.store.WithTx(ctx, func(tx storage.Store) error {
		var e error
		ack, e = (service.ArtifactHookService{Store: tx}).Invoke(ctx, r, r.Binding.Actor)
		return e
	})
	return ack, err
}

func TestDraftReplacementConcurrentActorsOneWins(t *testing.T) {
	d, _ := releasedDraft(t)
	sqlitetest.ForceTaskStatus(t, d.coord.Store.(*sqlite.SQLiteStore), d.scope.TaskRef, "needs_design", "")
	// Race signed reservations first so either actor may take the sole guard.
	type admission struct {
		actor  string
		result daemonproto.AdhocEffectResult
		err    error
	}
	admitted := make(chan admission, 2)
	start := make(chan struct{})
	actors := []string{"second", "third"}
	for _, actor := range actors {
		contender := d
		contender.actor = actor
		p := contender.request(t, "reserve", nil)
		go func() {
			<-start
			result, err := d.coord.Apply(t.Context(), p)
			admitted <- admission{actor, result, err}
		}()
	}
	close(start)
	one, two := <-admitted, <-admitted
	if one.result.Receipt.Phase != "reserved" {
		one, two = two, one
	}
	if one.err != nil || one.result.Receipt.Phase != "reserved" || two.err != nil || two.result.Receipt.Phase != "refused" {
		t.Fatal(one, two)
	}
	d.actor = one.actor
	d.apply(t, "activate", nil)
	var barrier sync.WaitGroup
	barrier.Add(2)
	h := competingPrepare{d.coord.Store, &barrier}
	type outcome struct {
		actor string
		calls int
		err   error
	}
	done := make(chan outcome, 2)
	for _, actor := range actors {
		go func() {
			b := executor.ArtifactBinding{Actor: actor, TaskRef: d.scope.TaskRef, RunID: "fixture-run" + actor, Generation: "1", WorkflowDigest: "sha"}
			calls, err := service.RunPrepareProbe(t, h, b)
			done <- outcome{actor, calls, err}
		}()
	}
	winner, loser := <-done, <-done
	if winner.calls == 0 {
		winner, loser = loser, winner
	}
	var conflict *executor.ArtifactError
	if winner.calls != 1 || winner.actor != d.actor || loser.calls != 0 || !errors.As(loser.err, &conflict) || conflict.Reason != "ARTIFACT_REVISION_CONFLICT" || !strings.Contains(conflict.Error(), winner.actor) {
		t.Fatalf("winner=%+v loser=%+v", winner, loser)
	}
}

func TestDraftReplacementRequiresEvidenceAndReservation(t *testing.T) {
	for _, missing := range []string{"artifact", "fail", "release", "prepare"} {
		t.Run(missing, func(t *testing.T) {
			d, a := failedDraft(t)
			request := &executor.ArtifactRequest{Phase: "prepare"}
			if missing == "prepare" {
				request = d.publication(a.Revision)
			} else {
				db := d.coord.Store.(*sqlite.SQLiteStore).DB()
				if _, err := db.Exec("DELETE FROM adhoc_effect_consumptions WHERE binding_id=? AND effect_kind=?", "fixture-bindingfirst", missing); err != nil {
					t.Fatal(err)
				}
			}
			result, err := d.coord.Apply(t.Context(), d.request(t, "artifact", request))
			if err != nil || result.Receipt.ArtifactReason != "ARTIFACT_REVISION_CONFLICT" {
				t.Fatal(err, result.Receipt)
			}
		})
	}
}

func TestDraftReplacementAbandonedReservation(t *testing.T) {
	d, _ := failedDraft(t)
	d.apply(t, "artifact", &executor.ArtifactRequest{Phase: "prepare"})
	d.apply(t, "fail", nil)
	d.apply(t, "release", nil)
	d.actor = "third"
	d.start(t)
	d.publish(t)
}

func timedOutDraft(t *testing.T, release bool) (draftRun, *executor.ArtifactAck) {
	t.Helper()
	i := conformancetest.NewAdhocIssuer(t)
	f, c := nativeAdhocFixture(t, i)
	d := draftRun{issuer: i, coord: c, scope: f.Scope, actor: "first", failReason: executor.ExecutionTimeoutReason}
	d.start(t)
	old := d.publish(t)
	d.apply(t, "fail", nil)
	if release {
		d.apply(t, "release", nil)
	}
	return d, old
}

func TestDraftReplacementAfterTimedOutRunRecordedAsFail(t *testing.T) {
	d, old := timedOutDraft(t, true)
	s := d.coord.Store
	beforeDesign, err := s.GetDesign(t.Context(), old.StoredRef)
	if err != nil {
		t.Fatal(err)
	}
	beforeReview, err := s.GetReviewResult(t.Context(), old.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.GetTask(t.Context(), d.scope.TaskRef)
	if err != nil || task.Status != model.TaskStatusBlocked || task.LockedBy != "" || task.ClaimedBy != "" {
		t.Fatal(task, err)
	}

	d.actor = "second"
	d.failReason = ""
	d.start(t)
	a := d.publish(t)
	task, err = s.GetTask(t.Context(), d.scope.TaskRef)
	if err != nil || task.Status != model.TaskStatusDesignReady || a.Receipt == "" || a.Receipt == old.Receipt {
		t.Fatal(task, a, err)
	}
	current, err := s.GetDesignByTaskID(t.Context(), task.ID)
	if err != nil || current.Author != d.actor || current.ID == old.StoredRef || current.ID != a.StoredRef {
		t.Fatal(current, err)
	}
	afterDesign, err := s.GetDesign(t.Context(), old.StoredRef)
	if err != nil || !reflect.DeepEqual(beforeDesign, afterDesign) {
		t.Fatal(afterDesign, err)
	}
	afterReview, err := s.GetReviewResult(t.Context(), old.Receipt)
	if err != nil || !reflect.DeepEqual(beforeReview, afterReview) {
		t.Fatal(afterReview, err)
	}
	newReview, err := s.GetReviewResult(t.Context(), a.Receipt)
	if err != nil || newReview.ID != a.Receipt {
		t.Fatal(newReview, err)
	}

	// Control: the same timeout fail without the acquisition release must not
	// permit a different acquisition to replace the draft at prepare.
	control, oldControl := timedOutDraft(t, false)
	controlTask, err := control.coord.Store.GetTask(t.Context(), control.scope.TaskRef)
	if err != nil {
		t.Fatal(err)
	}
	prepare := executor.ArtifactRequest{
		Version: 1, Phase: "prepare",
		Hook: process.ArtifactHook{Version: 1, Handler: "design.store_review"},
		Binding: executor.ArtifactBinding{
			Actor: "second", TaskRef: control.scope.TaskRef, RunID: "second-run", Attempt: 1, Generation: "1", Stage: "needs_design", Visit: 1, WorkflowDigest: "sha",
		},
	}
	executor.SealArtifactRequest(&prepare)
	ctx := sqlite.AdhocMutationContext(t.Context(), "second-binding")
	err = control.coord.Store.WithTx(ctx, func(tx storage.Store) error {
		_, e := (service.ArtifactHookService{Store: tx}).Invoke(ctx, prepare, "second")
		return e
	})
	var conflict *executor.ArtifactError
	if !errors.As(err, &conflict) || conflict.Reason != "ARTIFACT_REVISION_CONFLICT" {
		t.Fatalf("unreleased timeout prepare: %v", err)
	}
	controlDesign, err := control.coord.Store.GetDesign(t.Context(), oldControl.StoredRef)
	if err != nil || controlDesign.ID != oldControl.StoredRef {
		t.Fatal(controlDesign, err)
	}
	currentControl, err := control.coord.Store.GetDesignByTaskID(t.Context(), control.scope.TaskRef)
	if err != nil || currentControl.ID != oldControl.StoredRef {
		t.Fatal(currentControl, err)
	}
	unchangedTask, err := control.coord.Store.GetTask(t.Context(), control.scope.TaskRef)
	if err != nil || !reflect.DeepEqual(controlTask, unchangedTask) {
		t.Fatal(unchangedTask, err)
	}
}

func TestDraftReplacementPublishRollback(t *testing.T) {
	d, old := failedDraft(t)
	a := d.apply(t, "artifact", &executor.ArtifactRequest{Phase: "prepare"})
	if a.Revision != old.Revision || a.StoredRef != old.StoredRef {
		t.Fatal(a, old)
	}
	request := d.publication(a.Revision)
	request.Files = request.Files[:1]
	result, err := d.coord.Apply(t.Context(), d.request(t, "artifact", request))
	if err != nil || result.Receipt.ArtifactReason != "ARTIFACT_MISSING" {
		t.Fatal(result, err)
	}
	current, err := d.coord.Store.GetDesignByTaskID(t.Context(), d.scope.TaskRef)
	if err != nil || current.ID != old.StoredRef {
		t.Fatal(current, err)
	}
}
