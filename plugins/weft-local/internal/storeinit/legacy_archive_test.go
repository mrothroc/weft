package storeinit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func seedArchiveComparison(t *testing.T) (migrate.ProjectStoreResult, string, []byte) {
	t.Helper()
	fixture := seedLegacyCutover(t)
	project := filepath.Dir(filepath.Dir(fixture.SourceDB))
	data, err := os.ReadFile(fixture.SourceDB)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.SDLCDB, data, 0600); err != nil { //nolint:gosec // Fixture path belongs to this test's temporary project.
		t.Fatal(err)
	}
	plan := RunLegacyCutover(t.Context(), project, true)
	if plan.PreviewID == "" {
		t.Fatalf("preview omitted confirmation ID: %+v error=%+v", plan, plan.Error)
	}
	return fixture, plan.PreviewID, data
}

func TestLegacyArchiveDurabilityBarriers(t *testing.T) {
	for _, fail := range []string{
		"archive-recovery-file", "archive-recovery-dir", "archive-empty-retirement-dir",
		"archive-container", "archive-recovery-barrier", "archive-pending-file",
		"archive-pending-barrier", "archive-retired", "archive-retired-parent", "archive-complete", "",
	} {
		name := fail
		if name == "" {
			name = "success"
		}
		t.Run(name, func(t *testing.T) {
			fixture, id, original := seedArchiveComparison(t)
			result := fixture
			result.ArchiveOnly = true
			injected := false
			runLegacyProjectMigration(t.Context(), &result, id, func(stage string, handle *os.File) error {
				switch stage {
				case "archive-recovery-barrier", "archive-pending-barrier":
					if fail != "archive-complete" || !injected {
						assertArchiveBytes(t, fixture.SourceDB, original)
					}
				case "archive-retired", "archive-retired-parent", "archive-complete":
					assertArchiveAbsent(t, fixture.SourceDB)
				}
				if stage == fail {
					injected = true
					return errors.New("injected sync failure")
				}
				return handle.Sync()
			})
			assertArchiveBytes(t, fixture.SDLCDB, original)
			assertArchiveAbsent(t, fixture.QuestDB)
			if fail == "" {
				if result.Status != "archived" || result.Error != nil || result.PendingPath != "" {
					t.Fatalf("archive did not finish: %+v, error=%+v", result, result.Error)
				}
				assertArchiveBytes(t, filepath.Join(result.RecoveryDir, "weft.db"), original)
				assertArchiveBytes(t, filepath.Join(result.ArchiveDir, "weft.db"), original)
				return
			}
			if !injected || result.Status != "incomplete" || result.Error == nil {
				t.Fatalf("sync failure reported success: %+v, error=%+v", result, result.Error)
			}
			if !strings.HasPrefix(fail, "archive-retired") && fail != "archive-complete" {
				assertArchiveBytes(t, fixture.SourceDB, original)
			}
			if result.PendingPath != "" {
				if err := CheckLegacyStore(t.Context(), result.SDLCDB, filepath.Dir(filepath.Dir(result.SDLCDB))); err == nil || !strings.Contains(err.Error(), result.PendingPath) {
					t.Fatalf("startup admitted a pending archive: %v", err)
				}
				assertArchiveBytes(t, filepath.Join(result.RecoveryDir, "weft.db"), original)
			}
		})
	}
}

func TestLegacyArchiveProjectLockCoversOpenPools(t *testing.T) {
	fixture, id, original := seedArchiveComparison(t)
	project := filepath.Dir(filepath.Dir(fixture.SourceDB))
	// Explicit selection of the legacy family exercises the same lock inode
	// without being stopped by the canonical startup choice.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(alias, ".weft", "weft.db")
	store, err := OpenSQLite(legacy, alias, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, result := range []migrate.ProjectStoreResult{
		RunLegacyCutover(t.Context(), project, true),
		RunLegacyCutover(t.Context(), project, false),
		RunLegacyArchive(t.Context(), project, id),
	} {
		if result.Error == nil || result.Error.Kind != "project_store_busy" || result.PreviewID != "" {
			t.Errorf("open pool did not exclude project maintenance: %+v error=%+v", result, result.Error)
		}
	}
	assertArchiveBytes(t, fixture.SDLCDB, original)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	preview := RunLegacyCutover(t.Context(), project, true)
	if preview.PreviewID == "" {
		t.Fatalf("closed pool still blocks preview: %+v error=%+v", preview, preview.Error)
	}
	state := filepath.Dir(fixture.SDLCDB)
	hold, err := storepaths.LockProjectStore(state, false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Close() }()
	if _, err := OpenSQLite(legacy, alias, false); !errors.Is(err, storepaths.ErrProjectStoreLockTimeout) {
		t.Errorf("exclusive lock did not exclude explicit write opener: %v", err)
	}
	if _, err := sqlite.NewReadOnly(legacy); !errors.Is(err, storepaths.ErrProjectStoreLockTimeout) {
		t.Errorf("exclusive lock did not exclude explicit read-only opener: %v", err)
	}
}

func TestLegacyPreviewLeavesAbsentStateAbsent(t *testing.T) {
	project := t.TempDir()
	path := filepath.Join(project, ".weft", "sdlc.db")
	if err := CheckLegacyStore(t.Context(), path, project); err != nil {
		t.Fatal(err)
	}
	result := RunLegacyCutover(t.Context(), project, true)
	if result.Status != "no_legacy_store" || result.PreviewID != "" {
		t.Fatalf("absent preview: %+v error=%+v", result, result.Error)
	}
	assertArchiveAbsent(t, filepath.Dir(path))
}

func assertArchiveBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(want) {
		t.Fatalf("bytes differ at %s: %v", path, err)
	}
}

func assertArchiveAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected absent %s: %v", path, err)
	}
}

func TestConcurrentFirstProjectStoreOpen(t *testing.T) {
	project := t.TempDir()
	state := filepath.Join(project, storepaths.DirName)
	path := filepath.Join(state, storepaths.ProjectDBFileName)
	lock := filepath.Join(state, "project-store.lock")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	assertArchiveAbsent(t, path)
	assertArchiveAbsent(t, lock)
	probe, err := storepaths.ProbeProjectStore(state, false)
	if err != nil || probe == nil {
		t.Fatalf("acquire read probe before publication: %v", err)
	}
	const openers = 4
	type result struct {
		index int
		store *sqlite.SQLiteStore
		err   error
	}
	ready := make(chan struct{}, openers)
	start := make(chan struct{})
	admitted := make(chan *storepaths.ProjectStoreGuard, openers)
	finished := make(chan result, openers)
	var permits [openers]chan struct{}
	var pools [openers]*sqlite.SQLiteStore
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		if probe != nil {
			_ = probe.Close()
		}
		workers.Wait()
		close(finished)
		for outcome := range finished {
			pools[outcome.index] = outcome.store
		}
		for _, pool := range pools {
			_ = pool.Close()
		}
	}()
	assertArchiveAbsent(t, lock)
	for i := range openers {
		permits[i] = make(chan struct{})
		workers.Go(func() {
			ready <- struct{}{}
			select {
			case <-ctx.Done():
				return
			case <-start:
			}
			store, err := sqlite.NewWithContext(ctx, path, project, false, sqlite.WithProjectStoreAdmission(nil, func(guard *storepaths.ProjectStoreGuard) error {
				admitted <- guard
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-permits[i]:
					return nil
				}
			}))
			finished <- result{i, store, err}
		})
	}
	for range openers {
		<-ready
	}
	close(start)
	for range openers {
		select {
		case guard := <-admitted:
			if err := guard.Verify(); err != nil {
				t.Fatal(err)
			}
		case outcome := <-finished:
			pools[outcome.index] = outcome.store
			t.Errorf("opener %d finished before SQLite admission was released: %v", outcome.index, outcome.err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for first-open admission")
		}
	}
	if t.Failed() {
		return
	}
	assertArchiveAbsent(t, path)
	before, err := os.Lstat(lock)
	if err != nil {
		t.Fatal(err)
	}
	for i, permit := range permits {
		close(permit)
		select {
		case outcome := <-finished:
			pools[outcome.index] = outcome.store
			if outcome.err != nil {
				t.Fatal(outcome.err)
			}
			if outcome.index != i {
				t.Fatalf("opener %d finished before its permit, released opener %d", outcome.index, i)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for an admitted SQLite open")
		}
		if _, err := pools[i].ListProjects(ctx, storage.ProjectFilter{}); err != nil {
			t.Fatal(err)
		}
	}
	after, err := os.Lstat(lock)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("first opens changed the published lock inode: %v", err)
	}
	for i, pool := range pools {
		if err := pool.Close(); err != nil {
			t.Fatal(err)
		}
		pools[i] = nil
	}
	if preview := RunLegacyCutover(t.Context(), project, true); preview.Error == nil || preview.Error.Kind != "project_store_busy" {
		t.Fatalf("preview crossed a probe admitted before publication: %+v", preview)
	}
	if err := probe.Verify(); err != nil {
		t.Fatalf("read probe could not adopt the published lock: %v", err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	probe = nil
	if preview := RunLegacyCutover(t.Context(), project, true); preview.Error != nil {
		t.Fatalf("closed probe still blocks preview: %+v", preview.Error)
	}
}

func TestLegacyArchiveBarriersExcludeOtherProcesses(t *testing.T) {
	for _, barrier := range []string{"archive-recovery-barrier", "archive-complete"} {
		t.Run(barrier, func(t *testing.T) {
			fixture, id, original := seedArchiveComparison(t)
			project := filepath.Dir(filepath.Dir(fixture.SourceDB))
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, binary, "-test.run=^TestLegacyArchiveBarrierChild$")
			child.Env = append(os.Environ(), "GO_WEFT_ARCHIVE_CHILD_PROJECT="+project, "GO_WEFT_ARCHIVE_CHILD_ID="+id,
				"GO_WEFT_ARCHIVE_CHILD_BARRIER="+barrier, "WEFT_RUNTIME_DIR="+t.TempDir())
			input, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			output, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			child.Stderr = &stderr
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			waited := false
			t.Cleanup(func() {
				if !waited {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
				_ = input.Close()
			})
			reader := bufio.NewReader(output)
			if line, err := reader.ReadString('\n'); err != nil || strings.TrimSpace(line) != "archive paused" {
				t.Fatalf("archive did not reach barrier: %q %v", line, err)
			}
			alias := filepath.Join(t.TempDir(), "alias")
			if err := os.Symlink(project, alias); err != nil {
				t.Fatal(err)
			}
			for _, result := range []migrate.ProjectStoreResult{
				RunLegacyCutover(t.Context(), alias, true), RunLegacyCutover(t.Context(), alias, false),
				RunLegacyArchive(t.Context(), alias, id),
			} {
				if result.Error == nil || result.Error.Kind != "project_store_busy" || result.PreviewID != "" {
					t.Errorf("competing migration crossed barrier: %+v error=%+v", result, result.Error)
				}
			}
			type openResult struct {
				err     error
				elapsed time.Duration
			}
			opened := make(chan openResult, 1)
			go func() {
				start := time.Now()
				store, err := OpenSQLite(fixture.SDLCDB, project, false)
				elapsed := time.Since(start)
				if store != nil {
					_ = store.Close()
					err = errors.New("SQLite opened behind the archive guard")
				}
				opened <- openResult{err, elapsed}
			}()
			watchdog := time.NewTimer(8 * time.Second)
			defer watchdog.Stop()
			select {
			case outcome := <-opened:
				const lockWait = 2 * time.Second
				if !errors.Is(outcome.err, storepaths.ErrProjectStoreLockTimeout) || errors.Is(outcome.err, storepaths.ErrProjectStoreBusy) ||
					errors.Is(outcome.err, storepaths.ErrProjectStoreLockIO) || outcome.elapsed < lockWait || outcome.elapsed > lockWait+time.Second {
					t.Fatalf("SQLite open should time out behind archive, got %v after %s", outcome.err, outcome.elapsed)
				}
				t.Logf("SQLite opener timed out after %s: %v", outcome.elapsed, outcome.err)
			case <-watchdog.C:
				t.Fatal("SQLite open hung behind the archive guard")
			}
			assertArchiveBytes(t, fixture.SDLCDB, original)
			if barrier == "archive-recovery-barrier" {
				assertArchiveBytes(t, fixture.SourceDB, original)
			} else {
				assertArchiveAbsent(t, fixture.SourceDB)
			}
			if err := input.Close(); err != nil {
				t.Fatal(err)
			}
			tail, readErr := io.ReadAll(reader)
			waitErr := child.Wait()
			waited = true
			if err := errors.Join(readErr, waitErr); err != nil {
				t.Fatalf("holder did not finish: %v\n%s\n%s", err, tail, &stderr)
			}
			assertArchiveAbsent(t, fixture.SourceDB)
			assertArchiveBytes(t, fixture.SDLCDB, original)
			store, err := OpenSQLite(fixture.SDLCDB, project, false)
			if err != nil {
				t.Fatalf("SQLite open after archive released the guard: %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLegacyArchiveBarrierChild(t *testing.T) {
	project := os.Getenv("GO_WEFT_ARCHIVE_CHILD_PROJECT")
	if project == "" {
		return
	}
	result := migrate.NewProjectStoreResult(project, false)
	result.ArchiveOnly = true
	barrier := os.Getenv("GO_WEFT_ARCHIVE_CHILD_BARRIER")
	runLegacyProjectMigration(t.Context(), &result, os.Getenv("GO_WEFT_ARCHIVE_CHILD_ID"), func(stage string, file *os.File) error {
		if stage == barrier {
			if _, err := fmt.Fprintln(os.Stdout, "archive paused"); err != nil {
				return err
			}
			if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
				return err
			}
		}
		return file.Sync()
	})
	if result.Status != "archived" {
		t.Fatalf("holder result: %+v error=%+v", result, result.Error)
	}
}

func TestLegacyArchiveRejectsRetirementConflicts(t *testing.T) {
	for _, conflict := range []string{"weft.db", "weft.db-wal", "weft.db-shm"} {
		t.Run(conflict, func(t *testing.T) {
			fixture, _, original := seedArchiveComparison(t)
			for _, suffix := range []string{"-wal", "-shm"} {
				if err := os.WriteFile(fixture.SourceDB+suffix, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			state := filepath.Dir(fixture.SourceDB)
			project := filepath.Dir(state)
			preview := RunLegacyCutover(t.Context(), project, true)
			if preview.PreviewID == "" {
				t.Fatalf("no preview for closed family: %+v error=%+v", preview, preview.Error)
			}
			result := fixture
			result.ArchiveOnly = true
			runLegacyProjectMigration(t.Context(), &result, preview.PreviewID, func(stage string, handle *os.File) error {
				if stage == "archive-pending-barrier" {
					dirs, err := filepath.Glob(filepath.Join(state, ".legacy-archive-*", "retired"))
					if err != nil || len(dirs) != 1 {
						t.Fatalf("archive directory: %v %v", dirs, err)
					}
					if err := os.Mkdir(filepath.Join(dirs[0], conflict), 0700); err != nil {
						t.Fatal(err)
					}
				}
				return handle.Sync()
			})
			if result.Status != "incomplete" || result.PendingPath == "" || result.Error == nil ||
				!strings.Contains(result.Error.Message, conflict) {
				t.Fatalf("retirement conflict was lost: %+v error=%+v", result, result.Error)
			}
			assertArchiveBytes(t, fixture.SDLCDB, original)
			assertArchiveBytes(t, filepath.Join(result.RecoveryDir, "weft.db"), original)
			for _, suffix := range []string{"-wal", "-shm"} {
				assertArchiveBytes(t, filepath.Join(result.RecoveryDir, "weft.db"+suffix), nil)
			}
			if err := CheckLegacyStore(t.Context(), fixture.SDLCDB, project); !errors.Is(err, storepaths.ErrProjectArchivePending) {
				t.Errorf("partial retirement left startup admissible: %v", err)
			}
		})
	}
}

func TestLegacyArchiveWithholdsIncompletePreview(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		change     func(migrate.ProjectStoreResult) error
	}{
		{"corrupt canonical", "inspection_incomplete", func(f migrate.ProjectStoreResult) error {
			return os.WriteFile(f.SDLCDB, []byte("truncated database"), 0600)
		}},
		{"orphan WAL", "inspection_incomplete", func(f migrate.ProjectStoreResult) error {
			return errors.Join(os.Remove(f.SourceDB), os.WriteFile(f.SourceDB+"-wal", nil, 0600))
		}},
		{"hardlinked canonical", "inspection_incomplete", func(f migrate.ProjectStoreResult) error {
			return os.Link(f.SDLCDB, f.SDLCDB+".alias")
		}},
		{"symlinked legacy", "inspection_incomplete", func(f migrate.ProjectStoreResult) error {
			return errors.Join(os.Rename(f.SourceDB, f.SourceDB+".original"), os.Symlink(f.SourceDB+".original", f.SourceDB))
		}},
		{"non-private lock", "invalid_store_layout", func(f migrate.ProjectStoreResult) error {
			return os.WriteFile(filepath.Join(filepath.Dir(f.SourceDB), "project-store.lock"), nil, 0644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, id, _ := seedArchiveComparison(t)
			if err := tc.change(fixture); err != nil {
				t.Fatal(err)
			}
			project := filepath.Dir(filepath.Dir(fixture.SourceDB))
			preview := RunLegacyCutover(t.Context(), project, true)
			if preview.PreviewID != "" || preview.Error == nil || preview.Error.Kind != tc.kind {
				t.Fatalf("unsafe preview: %+v error=%+v", preview, preview.Error)
			}
			applied := RunLegacyArchive(t.Context(), project, id)
			if applied.Error == nil || applied.ArchiveDir != "" || applied.PendingPath != "" {
				t.Errorf("stale preview granted file effects: %+v error=%+v", applied, applied.Error)
			}
		})
	}
}

func TestLegacyPreviewArbitratesFirstProjectStoreOpen(t *testing.T) {
	project := t.TempDir()
	state := filepath.Join(project, ".weft")
	path := filepath.Join(state, "sdlc.db")
	before := RunLegacyCutover(t.Context(), project, true)
	if before.Status != "no_legacy_store" || before.PreviewID != "" {
		t.Fatalf("preview before state creation: %+v", before)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	probe, err := storepaths.ProbeProjectStore(state, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSQLite(path, project, false); !errors.Is(err, storepaths.ErrProjectStoreLockTimeout) {
		t.Errorf("first writer crossed a preview before lock publication: %v", err)
	}
	leaf := filepath.Join(state, "project-store.lock")
	assertArchiveAbsent(t, leaf)
	assertArchiveAbsent(t, path)
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	first, err := storepaths.LockProjectStore(state, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSQLite(path, project, false); !errors.Is(err, storepaths.ErrProjectStoreLockTimeout) {
		t.Errorf("first writer crossed exclusive inspection: %v", err)
	}
	assertArchiveAbsent(t, path)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(leaf)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := storepaths.LockProjectStore(state, false, false)
	if err != nil {
		t.Fatal(err)
	}
	preview := RunLegacyCutover(t.Context(), project, true)
	if preview.Error == nil || preview.Error.Kind != "project_store_busy" || preview.PreviewID != "" || len(preview.Comparison) != 0 {
		t.Errorf("preview crossed first writer before its SQLite open: %+v error=%+v", preview, preview.Error)
	}
	assertArchiveAbsent(t, path)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSQLite(path, project, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(leaf)
	if err != nil || !os.SameFile(info, after) {
		t.Fatalf("opening replaced the project lock inode: %v", err)
	}
}
