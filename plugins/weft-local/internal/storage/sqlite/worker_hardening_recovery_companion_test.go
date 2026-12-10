package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type hardeningRecoveryReceipt struct {
	Kind, Winner, HoldID string
	Release              public.WorkerReleaseHoldParams
	Audit                *public.WorkerHoldReleaseAudit
}

type hardeningRecoveryCall struct {
	census  *public.WorkerProcessRecoveryApplyParams
	release *public.WorkerReleaseHoldParams
}
type hardeningRecoveryResult struct {
	census  public.WorkerProcessRecoveryApplyResult
	release public.WorkerReleaseHoldResult
}

func (p hardeningRecoveryCall) apply(ctx context.Context, s *SQLiteStore, clock func() time.Time) (hardeningRecoveryResult, error) {
	var result hardeningRecoveryResult
	err := s.WithTx(ctx, func(store storage.Store) error {
		tx, ok := store.(*txStore)
		if !ok {
			return errors.New("recovery requires native owner transaction")
		}
		actor := "uid:" + strconv.Itoa(os.Getuid())
		var err error
		if p.census != nil {
			result.census, err = tx.ApplyProcessRecovery(ctx, *p.census, actor, clock, nil)
		} else {
			result.release, err = tx.ReleaseProcessHold(ctx, *p.release, actor, clock, nil)
		}
		return err
	})
	return result, err
}

func TestWorkerHardeningRecoveryCompanion(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ACTIVE") != "1" {
		t.Skip("private recovery companion")
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" {
		t.Fatal("recovery companion requires isolated bootstrap")
	}
	root := hardeningRecoveryBootstrap(t)
	winner := os.Getenv("GO_WORKER_HARDENING_WINNER")
	if winner != "census" && winner != "release" {
		t.Fatal("unbound recovery winner order")
	}
	// The setup provider has exited. Reopening the native store reconstructs all
	// custody from durable state; no volatile provider capture survives this point.
	s, err := New(filepath.Join(root, ".weft", "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	s.DB().SetMaxOpenConns(1)
	var sequence int
	var schema, file string
	if err := s.DB().QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&sequence, &schema, &file); err != nil || schema != "main" || filepath.Clean(file) != filepath.Join(root, ".weft", "sdlc.db") {
		t.Fatal("recovery companion opened another native store file", err)
	}
	other, err := New(filepath.Join(root, ".weft", "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	}()
	other.DB().SetMaxOpenConns(1)
	if _, err := other.DB().ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	holds, err := s.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal("restart lost retained hold", err)
	}
	h := holds[0]
	if h.Revision != 1 || h.CapacityState != "held" || h.Recovery == nil || len(h.Recovery.Launches) != 1 || h.Recovery.Launches[0].Phase != "finished" || h.Recovery.Launches[0].Evidence == nil || !h.Recovery.Launches[0].Evidence.NotStarted {
		t.Fatal("restart changed frozen recovery inventory")
	}
	record := *h.Recovery
	files, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	original, readErr := files.ReadFile("recovery-original.json")
	closeErr := files.Close()
	if readErr != nil || closeErr != nil {
		t.Fatal("pre-restart identity receipt unavailable", readErr, closeErr)
	}
	var identity struct {
		HoldID               string `json:"hold_id"`
		Revision             uint64 `json:"revision"`
		Digest               string `json:"digest"`
		Generation           string `json:"generation"`
		RetirementGeneration string `json:"retirement_generation"`
		TaskID               string `json:"task_id"`
		ExecutionID          string `json:"execution_id"`
		RunID                string `json:"run_id"`
		Attempt              uint64 `json:"attempt"`
	}
	if json.Unmarshal(original, &identity) != nil || identity.HoldID != h.ID || identity.Revision != h.Revision || identity.Digest != record.Digest || identity.Generation != h.Lease.Generation || identity.RetirementGeneration != h.RetirementGeneration || identity.TaskID != h.TaskID || identity.ExecutionID != h.ExecutionID || identity.RunID != h.RunID || identity.Attempt != h.Attempt {
		t.Fatal("restart changed original hold identity, revision or recovery digest")
	}
	load := hardeningStartRecoveryLoad(t, root)
	load.checkpoint(t)
	if err := syscall.SetNonblock(3, true); err != nil {
		t.Fatal(err)
	}
	input, output := os.NewFile(3, "recovery-commands"), os.NewFile(4, "recovery-events")
	if input == nil || output == nil {
		t.Fatal("missing recovery owner control pipes")
	}
	defer func() { _ = input.Close(); _ = output.Close() }() // Owned phase pipe cleanup.
	writer, reader := transport.NewWriter(output), transport.NewReader(input)
	if err := writer.WriteFrame(hardeningRecoveryReceipt{Kind: "loaded", Winner: winner, HoldID: h.ID}); err != nil {
		t.Fatal(err)
	}
	if command := hardeningRecoveryCommand(t, input, reader); command != "race" {
		t.Fatal("missing assembled held-slot positive control")
	}
	begin := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
	beginCall := hardeningRecoveryCall{census: &begin}
	admitted, err := beginCall.apply(t.Context(), s, time.Now)
	if err != nil || admitted.census.ResultingHoldRevision != 2 {
		t.Fatal("begin census failed under worker load", err)
	}
	finish := begin
	finish.Action, finish.OperationID, finish.CensusID, finish.ExpectedHoldRevision = "finish_census", uuid.NewString(), begin.OperationID, 2
	finish.Observation = &record
	finish.Drain = &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}}
	release := public.WorkerReleaseHoldParams{HoldID: h.ID, ExpectedHoldRevision: 2, OperationID: uuid.NewString(), Reason: "integration recovery race"}
	censusCall, releaseCall := hardeningRecoveryCall{census: &finish}, hardeningRecoveryCall{release: &release}
	before, err := s.GetProcessHold(t.Context(), h.ID)
	if err != nil || before.Revision != 2 || before.PendingCensusID != begin.OperationID {
		t.Fatal("begin census did not reserve one revision", err)
	}
	// These fresh stale intents run while the hold is still held. A resolved-state
	// guard cannot hide removal of the expected-revision authority fence.
	staleRelease := release
	staleRelease.OperationID, staleRelease.ExpectedHoldRevision = uuid.NewString(), 1
	if _, err := (hardeningRecoveryCall{release: &staleRelease}).apply(t.Context(), s, time.Now); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("stale audited release revision was accepted", err)
	}
	hardeningRecoveryUnchanged(t, s, before)
	staleFinish := finish
	staleFinish.OperationID, staleFinish.ExpectedHoldRevision = uuid.NewString(), 1
	if _, err := (hardeningRecoveryCall{census: &staleFinish}).apply(t.Context(), s, time.Now); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("stale recovery census revision was accepted", err)
	}
	hardeningRecoveryUnchanged(t, s, before)
	hardeningRecoveryOperationCount(t, s, staleRelease.OperationID, 0)
	hardeningRecoveryOperationCount(t, s, staleFinish.OperationID, 0)
	first, second := censusCall, releaseCall
	if winner == "release" {
		first, second = second, first
	}
	won := hardeningRecoveryResolveRace(t, s, other, first, second, load)
	if _, err := second.apply(t.Context(), other, time.Now); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("recovery race loser did not return typed conflict", err)
	}
	after, err := s.GetProcessHold(t.Context(), h.ID)
	if err != nil || after.Revision != 3 || after.PendingCensusID != "" {
		t.Fatal("recovery resolution did not advance exactly once", err)
	}
	if after.TaskID != h.TaskID || after.WorkerID != h.WorkerID || after.QueueID != h.QueueID || after.RunID != h.RunID || after.Attempt != h.Attempt || after.ExecutionID != h.ExecutionID || after.Lease != h.Lease || after.Root != h.Root || after.Recovery == nil || after.Recovery.Digest != record.Digest {
		t.Fatal("recovery resolution changed original custody identity")
	}
	if winner == "census" && (after.CapacityState != "proven_drained" || after.Release != nil) || winner == "release" && (after.CapacityState != "operator_released_unproven" || after.Release == nil) {
		t.Fatal("recovery loser overwrote winner state")
	}
	if winner == "census" && after.MaterialState != "proven_drained" || winner == "release" && after.MaterialState != h.MaterialState {
		t.Fatal("recovery resolution changed material custody without proof")
	}
	// Replaying the exact original winner returns its immutable receipt, without
	// another capacity/revision transition. The old begin receipt also survives.
	replay, err := first.apply(t.Context(), s, time.Now)
	if err != nil {
		t.Fatal("winning recovery receipt did not replay", err)
	}
	if winner == "census" {
		if !replay.census.Replayed {
			t.Fatal("census winner not marked replay")
		}
		replay.census.Replayed = false
	} else {
		if !replay.release.Replayed {
			t.Fatal("release winner not marked replay")
		}
		replay.release.Replayed = false
	}
	if !reflect.DeepEqual(replay, won) {
		t.Fatal("winning recovery receipt changed during replay")
	}
	hardeningRecoveryUnchanged(t, s, after)
	replayBegin := begin
	replayBegin.Action = "read_receipt"
	replayBegin.RecoveryDigest = "" // The production read decoder forbids proof members.
	historical, err := (hardeningRecoveryCall{census: &replayBegin}).apply(t.Context(), s, time.Now)
	if err != nil {
		t.Fatal("begin historical receipt unavailable", err)
	}
	historical.census.Replayed = false
	if !reflect.DeepEqual(historical, admitted) {
		t.Fatal("begin historical receipt changed")
	}
	finishCount := 0
	if winner == "census" {
		finishCount = 1
	}
	hardeningRecoveryOperationCount(t, s, finish.OperationID, finishCount)
	hardeningRecoveryOperationCount(t, s, begin.OperationID, 1)
	if _, err := second.apply(t.Context(), other, time.Now); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("losing operation replay became successful", err)
	}
	var releaseCount int
	if err := s.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM worker_process_holds WHERE release_operation_id=?", release.OperationID).Scan(&releaseCount); err != nil {
		t.Fatal(err)
	}
	if releaseCount != 1-finishCount {
		t.Fatal("losing release left an audit receipt")
	}
	load.checkpoint(t)
	t.Logf("arm=B evidence=Composed winner=%s workers=8 revisions=1,2,3 real_sqlite_busy=1", winner)
	// Keep the same eight workers renewing until the parent's assembled CLI
	// checks have completed. The phase channel carries no lease credentials.
	event := hardeningRecoveryReceipt{Kind: "composed", Winner: winner, HoldID: h.ID, Release: release}
	if after.Release != nil {
		event.Audit = &after.Release.Audit
	}
	if err := writer.WriteFrame(event); err != nil {
		t.Fatal(err)
	}
	for {
		command := hardeningRecoveryCommand(t, input, reader)
		switch command {
		case "checkpoint":
			load.checkpoint(t)
			if err := writer.WriteFrame(hardeningRecoveryReceipt{Kind: "checkpoint"}); err != nil {
				t.Fatal(err)
			}
		case "finish":
			load.finish(t)
			hardeningRecoveryUnchanged(t, s, after)
			return
		default:
			t.Fatal("unknown recovery owner command")
		}
	}
}

func hardeningRecoveryUnchanged(t *testing.T, s *SQLiteStore, want *storage.ProcessHold) {
	t.Helper()
	got, err := s.GetProcessHold(t.Context(), want.ID)
	if err != nil || got == nil || !got.Equal(*want) {
		t.Fatal("refused/replayed operation changed durable hold", err)
	}
}
func hardeningRecoveryOperationCount(t *testing.T, s *SQLiteStore, id string, want int) {
	t.Helper()
	var count int
	if err := s.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM worker_process_recovery_operations WHERE operation_id=?", id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatal("recovery operation receipt count changed")
	}
}

func hardeningRecoveryCommand(t *testing.T, input *os.File, reader *transport.Reader) string {
	t.Helper()
	// A fail-only watchdog; only an explicit parent frame advances the phase.
	if err := input.SetReadDeadline(time.Now().Add(90 * time.Second)); err != nil {
		t.Fatal(err)
	}
	raw, err := reader.ReadFrame()
	var command string
	if err != nil || json.Unmarshal(raw, &command) != nil {
		t.Fatal("assembled owner handshake failed", err)
	}
	return command
}

// hardeningRecoveryBootstrap returns the project root rebuilt from the private
// temporary base and the checked local remainder, so the caller uses the
// confined path and never reads the raw environment value again.
func hardeningRecoveryBootstrap(t *testing.T) string {
	t.Helper()
	temporary, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := ""
	for _, key := range []string{"HOME", "WEFT_PROJECT_ROOT", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE"} {
		confined := ""
		for _, base := range []string{temporary, os.TempDir()} {
			relative, err := filepath.Rel(base, os.Getenv(key))
			if err == nil && relative != "." && filepath.IsLocal(relative) {
				confined = filepath.Join(base, relative)
			}
		}
		if confined == "" {
			t.Fatalf("%s is not an isolated temporary path", key)
		}
		files, err := os.OpenRoot(confined)
		if err != nil {
			t.Fatal(err)
		}
		info, err := files.Stat(".")
		closeErr := files.Close()
		if err != nil || closeErr != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("%s is not a private directory", key)
		}
		if key == "WEFT_PROJECT_ROOT" {
			root = confined
		}
	}
	if os.Getenv("WEFT_HOME") != filepath.Join(os.Getenv("HOME"), ".weft") {
		t.Fatal("invalid isolated home bootstrap")
	}
	return root
}

// Reserve the real writer first, then spend at most one quarter of the actual
// remaining confirmed validity. If admission waited too long, the clock seam
// aborts without effects and requests another sealed eight-worker checkpoint.
func hardeningRecoveryResolveRace(t *testing.T, s, other *SQLiteStore, first, second hardeningRecoveryCall, load *hardeningRecoveryLoad) hardeningRecoveryResult {
	t.Helper()
	watchdog := time.NewTimer(30 * time.Second)
	defer watchdog.Stop()
	for {
		select {
		case <-watchdog.C:
			t.Fatal("hang watchdog: no fresh recovery contention window")
		default:
		}
		load.checkpoint(t)
		earliest := load.deadlines[0]
		for _, d := range load.deadlines {
			if d.Before(earliest) {
				earliest = d
			}
		}
		entered, commit := make(chan struct{}), make(chan struct{})
		type outcome struct {
			result    hardeningRecoveryResult
			err       error
			committed time.Time
			refresh   bool
		}
		done := make(chan outcome, 1)
		var cutoff time.Time
		refresh := false // Only the writer goroutine touches this; its receipt publishes it.
		clock := func() time.Time {
			now := time.Now()
			remaining := earliest.Sub(now)
			if remaining < 2*time.Second {
				refresh = true
				return time.Time{}
			}
			cutoff = now.Add(remaining / 4)
			close(entered) // Publishes cutoff only after actual native writer admission.
			timer := time.NewTimer(time.Until(cutoff))
			defer timer.Stop()
			select {
			case <-commit:
				if time.Now().Before(cutoff) {
					return time.Now()
				}
			case <-timer.C:
			case <-t.Context().Done():
			}
			return time.Time{} // Roll back rather than exceed this test's writer budget.
		}
		go func() {
			result, err := first.apply(t.Context(), s, clock)
			done <- outcome{result, err, time.Now(), refresh}
		}()
		select {
		case <-entered:
		case result := <-done:
			if result.refresh {
				continue
			}
			t.Fatal("winner did not reach native reserved writer", result.err)
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		// This losing owner operation makes an actual SQLite write attempt while
		// the winner holds its reserved native writer. No fake lock orders the CAS.
		_, busyErr := second.apply(t.Context(), other, time.Now)
		close(commit)
		won := <-done
		var sqliteCode interface{ Code() int }
		if !errors.As(busyErr, &sqliteCode) || sqliteCode.Code() != 5 {
			t.Fatal("recovery loser did not encounter real SQLite writer contention", busyErr)
		}
		if won.err != nil || !won.committed.Before(cutoff) {
			t.Fatal("test recovery writer exceeded confirmed-deadline budget", won.err)
		}
		if _, err := other.DB().ExecContext(t.Context(), "PRAGMA busy_timeout=5000"); err != nil {
			t.Fatal(err)
		}
		return won.result
	}
}
