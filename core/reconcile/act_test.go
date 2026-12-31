package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/result"
)

type actionLedger struct {
	sync.Mutex
	effects map[string]Action
}

type actionFixture struct {
	*actionLedger
	id             Identity
	checked, calls []Candidate
	checkErr       error
	before         func(Candidate) error
	badReceipt     *ActionReceipt
}

func (f *actionFixture) Preflight(_ context.Context, batch []Candidate) (Identity, error) {
	f.checked = batch
	return f.id, f.checkErr
}

func (f *actionFixture) Admit(_ context.Context, c Candidate) (ActionReceipt, error) {
	f.calls = append(f.calls, c)
	if f.before != nil {
		if err := f.before(c); err != nil {
			return ActionReceipt{}, err
		}
	}
	f.Lock()
	defer f.Unlock()
	_, seen := f.effects[c.AdmissionKey]
	if !seen {
		f.effects[c.AdmissionKey] = c.Action
	}
	if f.badReceipt != nil {
		return *f.badReceipt, nil
	}
	return ActionReceipt{AdmissionKey: c.AdmissionKey, AuditRef: "audit-" + c.AdmissionKey, Replay: seen}, nil
}

func actionReport(t *testing.T) (*Report, *actionFixture) {
	t.Helper()
	f := fixture()
	f.check = func(_ context.Context, name string) (result.Result, error) {
		return result.Result{GateName: name, Violations: []result.Violation{{Type: "missing"}}}, nil
	}
	r := f.report(t)
	for i, id := range []string{"a", "b"} {
		r.Items[i].Action = &Action{Kind: Dispatch, Subject: entity.Ref{Kind: "sample", ID: id}, RequiredAuthority: result.AuthorityAgent}
	}
	return r, &actionFixture{actionLedger: &actionLedger{effects: make(map[string]Action)}, id: f.snapshot.Identity}
}

func TestActDefaultRequestPerformsNoAction(t *testing.T) {
	r, f := actionReport(t)
	got, err := Act(t.Context(), ActionRequest{}, f.id, r, f)
	if err != nil || got.Report != r || len(got.Outcomes) != 0 || f.checked != nil || len(f.calls) != 0 {
		t.Fatalf("dry run %+v %v owner %+v", got, err, f)
	}
}

func TestActSerializedReportCannotSupplyActions(t *testing.T) {
	r, f := actionReport(t)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	got, err := Act(t.Context(), ActionRequest{Act: true}, f.id, &decoded, f)
	if err != nil || f.checked != nil || len(f.calls) != 0 || len(got.Outcomes) != 2 {
		t.Fatalf("serialized report %+v, %v", got, err)
	}
	for _, o := range got.Outcomes {
		if o.Status != Skipped || o.Reason != "no_action" {
			t.Fatalf("unexpected outcome %+v", o)
		}
	}
}

func TestActKeepsUndeclaredAndOperatorItems(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Item)
	}{
		{"advice only", func(i *Item) {
			i.Action = nil
			i.Remedy = &result.Remedy{Command: "example", RequiredAuthority: result.AuthorityAgent}
		}},
		{"operator", func(i *Item) { i.Action.RequiredAuthority = result.AuthorityOperator }},
		{"missing authority", func(i *Item) { i.Action.RequiredAuthority = "" }},
		{"unknown", func(i *Item) { i.Action.Kind = "other" }},
		{"blank", func(i *Item) { i.Action.Subject.ID = " " }},
		{"operator advice", func(i *Item) {
			i.Remedy = &result.Remedy{Command: "example", RequiredAuthority: result.AuthorityOperator}
		}},
		{"invalid advice", func(i *Item) { i.Reason = "invalid_remedy" }},
		{"unavailable", func(i *Item) { i.Kind = "not_evaluated"; i.Reason = "runtime_unavailable" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, f := actionReport(t)
			tc.edit(&r.Items[0])
			want := append([]Item(nil), r.Items...)
			got, err := Act(t.Context(), ActionRequest{Act: true}, f.id, r, f)
			if err != nil || !reflect.DeepEqual(got.Report.Items, want) ||
				len(f.checked) != 1 || len(f.calls) != 1 || f.calls[0].Action.Subject.ID != "b" ||
				got.Outcomes[0].Status != Skipped || got.Outcomes[0].Reason == "" || got.Outcomes[1].Status != Performed {
				t.Fatalf("%+v %v calls %+v", got, err, f.calls)
			}
		})
	}
}

func TestActNeverLaunchesRemedyCommand(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe")

	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho launched >> \"$0.started\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := probe + ".started"
	r, f := actionReport(t)
	for i := range r.Items {
		r.Items[i].Remedy = &result.Remedy{Command: probe, RequiredAuthority: result.AuthorityAgent}
	}
	r.Items[0].Action = nil
	if _, err := Act(t.Context(), ActionRequest{Act: true}, f.id, r, f); err != nil || len(f.calls) != 1 || f.calls[0].Action.Subject.ID != "b" {
		t.Fatalf("calls %+v, %v", f.calls, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unexpected process launch: %v", err)
	}
	if err := exec.CommandContext(t.Context(), probe).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("launch detector failed", err)
	}
}

func TestActOncePerActionAndEntityRevision(t *testing.T) {
	r, f := actionReport(t)
	r.Items = append(r.Items, r.Items[0])
	run := func(o *actionFixture) ActionResult {
		got, err := Act(t.Context(), ActionRequest{Act: true}, o.id, r, o)
		if err != nil {
			t.Error(err)
		}
		return got
	}
	got := run(f)
	if len(f.effects) != 2 || len(f.calls) != 2 || got.Outcomes[2].Status != Skipped || got.Outcomes[2].Receipt != got.Outcomes[0].Receipt {
		t.Fatalf("first %+v calls %+v", got, f.calls)
	}
	r.Items[0], r.Items[1] = r.Items[1], r.Items[0]
	r.Items[0].Description = "changed"
	other := &actionFixture{actionLedger: f.actionLedger, id: f.id}
	got = run(other)
	if len(f.effects) != 2 || got.Outcomes[0].Status != Skipped || !got.Outcomes[0].Receipt.Replay {
		t.Fatalf("replay %+v", got)
	}
	f.id.Revision = "2"
	other.id = f.id
	var wg sync.WaitGroup
	wg.Go(func() { run(f) })
	wg.Go(func() { run(other) })
	wg.Wait()
	if len(f.effects) != 4 {
		t.Fatalf("effects %+v", f.effects)
	}
}

func TestActSnapshotMismatchBeforeAnyAction(t *testing.T) {
	for _, edit := range []func(*Identity){
		func(i *Identity) { i.Entity.ID = "8" },
		func(i *Identity) { i.Revision = "2" },
		func(i *Identity) { i.DefinitionSHA256 = "different" },
	} {
		r, f := actionReport(t)
		id := f.id
		edit(&f.id)
		_, err := Act(t.Context(), ActionRequest{Act: true}, id, r, f)
		refusal, ok := errors.AsType[*Refusal](err)
		if !ok || refusal.Reason != "snapshot_mismatch" || len(f.checked) != 2 || len(f.calls) != 0 {
			t.Fatalf("owner %+v error %v", f, err)
		}
	}
}

func TestActAuthorityAndRestartFences(t *testing.T) {
	for _, cause := range []error{errors.New("restart required"), errors.New("access denied"), context.Canceled} {
		for _, late := range []bool{false, true} {
			r, f := actionReport(t)
			denial := &Refusal{Reason: "owner_unavailable", Cause: cause}
			if late {
				f.before = func(Candidate) error { return denial }
			} else {
				f.checkErr = denial
			}
			_, err := Act(t.Context(), ActionRequest{Act: true}, f.id, r, f)
			if !errors.Is(err, cause) || len(f.effects) != 0 || (!late && len(f.calls) != 0) || (late && len(f.calls) != 1) {
				t.Fatalf("owner %+v error %v", f, err)
			}
		}
	}
}

func TestActFailurePreservesPriorReceipts(t *testing.T) {
	r, f := actionReport(t)
	r.Items = append(r.Items, r.Items[0])
	lost := errors.New("authority lost")
	f.before = func(c Candidate) error {
		if c.Index == 1 {
			return lost
		}
		return nil
	}
	got, err := Act(t.Context(), ActionRequest{Act: true}, f.id, r, f)
	if !errors.Is(err, lost) || len(f.calls) != 2 || got.Outcomes[0].Receipt.AuditRef == "" || got.Outcomes[1].Status != Failed || got.Outcomes[2].Status != NotAttempted {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestActRequiresCorrelatedAudit(t *testing.T) {
	r, f := actionReport(t)
	key := actionKey(f.id, *r.Items[0].Action)
	for _, receipt := range []ActionReceipt{{}, {AdmissionKey: key}, {AdmissionKey: "other", AuditRef: "confirmed"}} {
		r, f = actionReport(t)
		f.badReceipt = &receipt
		if _, err := Act(t.Context(), ActionRequest{Act: true}, f.id, r, f); err == nil || len(f.calls) != 1 {
			t.Fatalf("accepted unconfirmed action %+v", receipt)
		}
	}
}

func TestActPlacementFailureContinues(t *testing.T) {
	r, f := actionReport(t)
	f.before = func(c Candidate) error {
		if c.Index == 0 {
			return &IndividualFailure{Key: c.AdmissionKey, Reason: "refused"}
		}
		return nil
	}
	out, err := Act(t.Context(), ActionRequest{Act: true}, f.id, r, f)
	if err == nil || out.Outcomes[0].Status != Failed || out.Outcomes[1].Status != Performed {
		t.Fatal(out, err)
	}
}
