package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// grantForNewRun stamps a second ad hoc run in the fixture's journal and mints
// a grant for it, so a task binding request can race a different acquisition.
func grantForNewRun(t *testing.T, f *fixture) adhoclease.Grant {
	t.Helper()
	return grantForNewRunAt(t, f, f.request.SourceRoot)
}

// grantForNewRunAt stamps a distinct ad hoc run in the fixture's journal and
// mints a grant for it under source. Reusing the one daemon.db with a second
// canonical source simulates a redispatch from a linked git worktree.
func grantForNewRunAt(t *testing.T, f *fixture, source string) adhoclease.Grant {
	t.Helper()
	key := "linked-run-" + t.Name()
	journal := admissionstore.New(f.config.Path)
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{
		Scope: "host", Kind: "enqueue", Key: key, Digest: key, Placement: "adhoc",
		FrozenRequest: []byte(`{"prompt":"fixture"}`),
	}, func() string { return "fixture-run-linked" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	request := f.request
	request.Admission = admission
	request.SourceRoot = source
	grant, err := f.store.Acquire(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func TestRetainedTaskBindingBlocksFreshRequest(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "task-ref"
	g1 := f.grant(t)
	first, err := f.store.RequestTaskBinding(t.Context(), g1, "owner", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	row, err := f.store.RetainedTaskBinding(t.Context(), g1.SourceRoot, "owner", "store", "task-ref")
	if err != nil || row == nil {
		t.Fatalf("retained lookup: row=%+v err=%v", row, err)
	}
	if row.ID != first.ID || row.Run != g1.Run.RunID || len(row.Command) == 0 {
		t.Fatalf("retained row lost identity or command: %+v", row)
	}
	if other, err := f.store.RetainedTaskBinding(t.Context(), g1.SourceRoot, "owner", "store", "other-task"); err != nil || other != nil {
		t.Fatalf("unrelated task reported retained: %+v %v", other, err)
	}

	// A different run's fresh request for the same task is refused in the
	// transaction, before any row is inserted, and carries the recovery row.
	g2 := grantForNewRun(t, f)
	_, err = f.store.RequestTaskBinding(t.Context(), g2, "owner", "store", "actor")
	var retained *adhoclease.TaskBindingRetainedError
	if !errors.As(err, &retained) {
		t.Fatalf("want TaskBindingRetainedError, got %T %v", err, err)
	}
	if retained.BindingID != first.ID || retained.RunID != g1.Run.RunID || len(retained.Command) == 0 {
		t.Fatalf("typed refusal lost fields: %+v", retained)
	}
	envelope := retained.PublicAdhocError()
	if envelope.Code != transport.ProtocolCodeConflict || envelope.ErrorKind() != adhoclease.ErrorKindTaskBindingRetained {
		t.Fatalf("envelope: %+v", envelope)
	}
	if command, _ := envelope.Details["recover_binding_command"].(string); command == "" {
		t.Fatalf("envelope lacks recover command: %+v", envelope.Details)
	}
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM adhoc_task_bindings`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("refused request created a binding: count=%d", count)
	}
}

// TestRetainedTaskBindingSpansLinkedWorktrees pins the partial unique index's
// real scope: (plugin_owner,plugin_store_id,task_ref) is store-wide, so a
// redispatch from a linked worktree whose source root differs must still be
// refused before Acquire, and the recovery command must name the originating
// grant's root rather than the caller's.
func TestRetainedTaskBindingSpansLinkedWorktrees(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "task-ref"
	g1 := f.grant(t)
	first, err := f.store.RequestTaskBinding(t.Context(), g1, "owner", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	// A linked worktree shares the daemon.db but is a distinct canonical source.
	linkedRoot := filepath.Join(filepath.Dir(f.config.Path), "linked-source")
	if err := os.Mkdir(linkedRoot, 0700); err != nil {
		t.Fatal(err)
	}
	sourceB, err := filepath.EvalSymlinks(linkedRoot)
	if err != nil {
		t.Fatal(err)
	}
	if sourceB == g1.SourceRoot {
		t.Fatalf("linked source unexpectedly equals originating source %q", sourceB)
	}

	row, err := f.store.RetainedTaskBinding(t.Context(), sourceB, "owner", "store", "task-ref")
	if err != nil || row == nil {
		t.Fatalf("retained lookup from linked root: row=%+v err=%v", row, err)
	}
	if row.ID != first.ID || row.Run != g1.Run.RunID {
		t.Fatalf("retained row lost identity: %+v", row)
	}
	command := strings.Join(row.Command, " ")
	if !strings.Contains(command, "--root "+g1.SourceRoot) {
		t.Fatalf("recovery command must name originating root %q: %q", g1.SourceRoot, command)
	}
	if strings.Contains(command, sourceB) {
		t.Fatalf("recovery command named caller root %q: %q", sourceB, command)
	}

	// A fresh request under B is refused in the transaction, before any row is
	// inserted, and carries the originating root's command.
	g2 := grantForNewRunAt(t, f, sourceB)
	_, err = f.store.RequestTaskBinding(t.Context(), g2, "owner", "store", "actor")
	var retained *adhoclease.TaskBindingRetainedError
	if !errors.As(err, &retained) {
		t.Fatalf("want TaskBindingRetainedError, got %T %v", err, err)
	}
	if retained.BindingID != first.ID || retained.RunID != g1.Run.RunID {
		t.Fatalf("typed refusal lost fields: %+v", retained)
	}
	if joined := strings.Join(retained.Command, " "); !strings.Contains(joined, "--root "+g1.SourceRoot) {
		t.Fatalf("refusal command must name originating root %q: %q", g1.SourceRoot, joined)
	}
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM adhoc_task_bindings`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("refused linked request created a binding: count=%d", count)
	}
}
