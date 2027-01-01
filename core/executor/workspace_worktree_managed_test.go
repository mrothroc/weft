package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func managedWorktreeFixture(t *testing.T) (Provisioner, string, string) {
	t.Helper()
	_, repo, tmp := worktreeCharacterizationRepo(t)
	base := filepath.Join(tmp, "managed base")
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, Lease: managedTestLease()})
	if err != nil {
		t.Fatal(err)
	}
	return p, repo, base
}

func managedCommit(t *testing.T, root, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
		t.Fatal(err)
	}
	worktreeCharacterizationGit(t, root, "add", "--", name)
	worktreeCharacterizationGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "-m", name)
}

func TestManagedWorktreeIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct{ name, a, b string }{{"distinct-task", "alpha", "beta"}, {"same-task", "same", "same"}} {
		t.Run(tc.name, func(t *testing.T) {
			p, repo, base := managedWorktreeFixture(t)
			ctx := context.Background()
			sourceHead := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD")
			sourceBranch := worktreeCharacterizationGit(t, repo, "branch", "--show-current")
			if err := os.WriteFile(filepath.Join(repo, "dirty-source"), []byte("uncopied"), 0600); err != nil {
				t.Fatal(err)
			}
			type acquisition struct {
				index int
				ws    *Workspace
				err   error
			}
			done := make(chan acquisition, 2)
			for index, task := range []string{tc.a, tc.b} {
				go func() {
					ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: task, RepoURL: repo})
					done <- acquisition{index, ws, err}
				}()
			}
			var workspaces [2]*Workspace
			var acquisitionErrors [2]error
			for range 2 {
				result := <-done
				acquisitionErrors[result.index] = result.err
				workspaces[result.index] = result.ws
			}
			for index, err := range acquisitionErrors {
				if err != nil {
					t.Fatalf("acquisition %d: %v", index, err)
				}
			}
			a, b := workspaces[0], workspaces[1]
			if a.ID == b.ID || a.RootDir == b.RootDir {
				t.Fatalf("acquisitions share ID/root: %+v %+v", a, b)
			}
			common := worktreeCharacterizationGit(t, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
			common, err := filepath.EvalSymlinks(common)
			if err != nil {
				t.Fatal(err)
			}
			canonicalBase, err := filepath.EvalSymlinks(base)
			if err != nil {
				t.Fatal(err)
			}
			group := filepath.Join(canonicalBase, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(common)))))
			var dirs, indices []string
			for _, ws := range []*Workspace{a, b} {
				want := filepath.Join(group, ws.ID, "tree")
				if ws.RootDir != want {
					t.Fatalf("root = %q, want managed location %q", ws.RootDir, want)
				}
				if strings.HasPrefix(ws.RootDir, repo+string(os.PathSeparator)) {
					t.Fatal("root is inside source checkout")
				}
				if _, err := os.Stat(filepath.Join(ws.RootDir, "dirty-source")); !os.IsNotExist(err) {
					t.Fatalf("dirty source was copied: %v", err)
				}
				if got := worktreeCharacterizationGit(t, ws.RootDir, "branch", "--show-current"); got != "weft/lease/"+ws.ID {
					t.Fatalf("branch = %q", got)
				}
				if got := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD"); got != sourceHead {
					t.Fatalf("base = %q, want source %q", got, sourceHead)
				}
				dirs = append(dirs, worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-dir"))
				indices = append(indices, worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "index"))
				for _, dir := range []string{canonicalBase, group, filepath.Dir(ws.RootDir), ws.RootDir} {
					stat, err := os.Stat(dir)
					if err != nil {
						t.Fatal(err)
					}
					if stat.Mode().Perm() != 0700 {
						t.Fatalf("directory %s permissions = %o", dir, stat.Mode().Perm())
					}
				}
			}
			if dirs[0] == dirs[1] || indices[0] == indices[1] || filepath.Join(dirs[0], "HEAD") == filepath.Join(dirs[1], "HEAD") {
				t.Fatal("shared Git directory, HEAD file or index")
			}
			bIndex, err := os.ReadFile(indices[1])
			if err != nil {
				t.Fatal(err)
			}
			managedCommit(t, a.RootDir, "change-a")
			if got := worktreeCharacterizationGit(t, b.RootDir, "rev-parse", "HEAD"); got != sourceHead {
				t.Fatalf("A moved B HEAD: %s", got)
			}
			after, err := os.ReadFile(indices[1])
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(bIndex) {
				t.Fatal("A changed B index")
			}
			if got := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD"); got != sourceHead {
				t.Fatal("A moved source HEAD")
			}
			if got := worktreeCharacterizationGit(t, repo, "branch", "--show-current"); got != sourceBranch {
				t.Fatal("source branch changed")
			}
			aHead := worktreeCharacterizationGit(t, a.RootDir, "rev-parse", "HEAD")
			managedCommit(t, repo, "later-source")
			if got := worktreeCharacterizationGit(t, a.RootDir, "rev-parse", "HEAD"); got != aHead {
				t.Fatal("source commit moved A HEAD")
			}
			if got := worktreeCharacterizationGit(t, b.RootDir, "rev-parse", "HEAD"); got != sourceHead {
				t.Fatal("source commit moved B HEAD")
			}
			c, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "later", RepoURL: repo})
			if err != nil {
				t.Fatal(err)
			}
			if got := worktreeCharacterizationGit(t, c.RootDir, "rev-parse", "HEAD"); got != worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD") {
				t.Fatal("new acquisition did not use new source HEAD")
			}
			for _, ws := range []*Workspace{a, b, c} {
				if err := p.Cleanup(ctx, ws); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestManagedWorktreeRecordAndCleanup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, repo, _ := managedWorktreeFixture(t)
	ctx := context.Background()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "record", RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if record.Version != WorktreeRecordVersion || record.WorkspaceID != ws.ID || record.RootDir != ws.RootDir || record.Branch != "weft/lease/"+ws.ID || record.CreatedAt.IsZero() || record.State != worktreeRecordReady {
		t.Fatalf("unexpected record: %+v", record)
	}
	if record.BaseCommit != worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD") {
		t.Fatal("record base differs from source HEAD")
	}
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
	round, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if !record.Equal(round) {
		t.Fatalf("record round trip differs: %+v %+v", record, round)
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0600 {
		t.Fatalf("record permissions = %o", stat.Mode().Perm())
	}
	worktreeCharacterizationGit(t, repo, "worktree", "lock", ws.RootDir)
	if err := p.Cleanup(ctx, ws); err == nil {
		t.Fatal("locked managed tree cleanup returned nil")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("refused removal lost record: %v", err)
	}
	worktreeCharacterizationGit(t, repo, "worktree", "unlock", ws.RootDir)
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(ws.RootDir)); !os.IsNotExist(err) {
		t.Fatalf("workspace directory remains: %v", err)
	}
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatalf("cleanup retry: %v", err)
	}
}

func TestManagedWorktreeQuarantinesRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, kind := range []string{"corrupt", "missing", "mismatched"} {
		t.Run(kind, func(t *testing.T) {
			p, repo, _ := managedWorktreeFixture(t)
			ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: kind, RepoURL: repo})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			corrupt := []byte("{broken")
			switch kind {
			case "corrupt":
				if err := os.WriteFile(path, corrupt, 0600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "mismatched":
				record, err := readWorktreeRecord(path)
				if err != nil {
					t.Fatal(err)
				}
				record.RootDir = repo
				if err := writeWorktreeRecord(path, *record); err != nil {
					t.Fatal(err)
				}
			}
			for attempt := 0; attempt < 2; attempt++ {
				if err := p.Cleanup(context.Background(), ws); err == nil || !strings.Contains(err.Error(), "quarantin") {
					t.Fatalf("untrusted record Cleanup = %v", err)
				}
				if _, err := os.Stat(ws.RootDir); err != nil {
					t.Fatalf("quarantine deleted tree: %v", err)
				}
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), worktreeQuarantineFileName)); err != nil {
				t.Fatalf("quarantine diagnostic missing: %v", err)
			}
			// A valid-looking replacement cannot implicitly clear a quarantine hold.
			if err := os.WriteFile(path, original, 0600); err != nil { //nolint:gosec // G703: this test restores saved fixture bytes only under its managed t.TempDir.
				t.Fatal(err)
			}
			if err := p.Cleanup(context.Background(), ws); err == nil || !strings.Contains(err.Error(), "quarantin") {
				t.Fatalf("restoring record bypassed quarantine: %v", err)
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatalf("restoring record lost quarantined root: %v", err)
			}
			if kind == "corrupt" {
				paths, err := filepath.Glob(path + ".quarantine-*")
				if err != nil || len(paths) != 1 {
					t.Fatalf("quarantined records = %v, %v", paths, err)
				}
				saved, err := os.ReadFile(paths[0])
				if err != nil || string(saved) != string(corrupt) {
					t.Fatalf("corrupt bytes not preserved: %q, %v", saved, err)
				}
			}
		})
	}
}

func TestManagedWorktreeAllocationFailureIsRecoverable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, repo, base := managedWorktreeFixture(t)
	// A real ref namespace conflict prevents creation of any weft/lease branch.
	worktreeCharacterizationGit(t, repo, "branch", "weft")
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "failed", RepoURL: repo})
	if err == nil || ws == nil {
		t.Fatalf("failed Git add = (%v, %v), want recoverable workspace and error", ws, err)
	}
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != worktreeRecordAllocating {
		t.Fatalf("failed add state = %s", record.State)
	}
	// Simulate restart: a fresh provisioner can finish cleanup from persisted data.
	fresh, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	recovered := &Workspace{RunID: record.RunID, TaskID: record.TaskID, ID: record.WorkspaceID, RootDir: record.RootDir, RepoURL: record.CommonDir, Mode: ModeWorktree}
	if err := fresh.Cleanup(context.Background(), recovered); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(ws.RootDir)); !os.IsNotExist(err) {
		t.Fatalf("failed allocation remains: %v", err)
	}
}

func TestManagedWorktreeRejectsSourceBase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, repo, _ := worktreeCharacterizationRepo(t)
	base := filepath.Join(repo, "managed")
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, Lease: managedTestLease()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "source-base", RepoURL: repo}); err == nil {
		t.Fatal("managed base inside source was admitted")
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("source checkout was modified: %v", err)
	}
}

func TestManagedWorktreePinsBaseBeforeGitAdd(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, repo, base := managedWorktreeFixture(t)
	before := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unlock, err := lockWorktreeRepository(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	type result struct {
		ws  *Workspace
		err error
	}
	done := make(chan result, 1)
	go func() {
		ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "pinned", RepoURL: repo})
		done <- result{ws, err}
	}()
	consumed := false
	defer func() {
		cancel()
		if unlock != nil {
			unlock()
			unlock = nil
		}
		if !consumed {
			<-done
		}
	}()
	var record *WorktreeRecord
	for record == nil {
		paths, err := filepath.Glob(filepath.Join(base, "*", "*", worktreeRecordFileName))
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) == 1 {
			record, err = readWorktreeRecord(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			break
		}
		select {
		case r := <-done:
			consumed = true
			t.Fatalf("provision returned before allocating record: %v", r.err)
		case <-ctx.Done():
			t.Fatal("allocation never became durable")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if record.BaseCommit != before || record.State != worktreeRecordAllocating {
		t.Fatalf("un-pinned allocation: %+v", record)
	}
	managedCommit(t, repo, "source-while-waiting")
	unlock()
	unlock = nil
	r := <-done
	consumed = true
	if r.err != nil {
		t.Fatal(r.err)
	}
	if got := worktreeCharacterizationGit(t, r.ws.RootDir, "rev-parse", "HEAD"); got != before {
		t.Fatalf("Git add used later source HEAD %s, want pinned %s", got, before)
	}
	if err := p.Cleanup(context.Background(), r.ws); err != nil {
		t.Fatal(err)
	}
}

func TestManagedWorktreeInitialRecordFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provisioner, repo, base := managedWorktreeFixture(t)
	p := provisioner.(*managedWorktreeProvisioner)
	failure := errors.New("injected allocating record write failure")
	var slot string
	p.writeRecord = func(path string, record WorktreeRecord) error {
		slot = filepath.Dir(path)
		// Simulate a failed writer leaving its temporary file behind.
		file, err := os.CreateTemp(slot, ".record-*")
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		return failure
	}
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "write-failure", RepoURL: repo})
	if !errors.Is(err, failure) {
		t.Fatalf("Provision = %v, want injected error", err)
	}
	if ws != nil {
		t.Errorf("failed initial record write returned workspace: %+v", ws)
	}
	if slot == "" {
		t.Fatal("record writer was not reached")
	}
	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Errorf("failed allocation directory remains: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(base, "*", "*", "quarantine.json"))
	if err != nil || len(files) != 0 {
		t.Fatalf("empty allocation was quarantined: %v, %v", files, err)
	}
}

func TestManagedWorktreeCleanupRequiresRepository(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, _, _ := managedWorktreeFixture(t)
	err := p.Cleanup(context.Background(), &Workspace{ID: strings.Repeat("a", 32), RootDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "requires the original repository path") {
		t.Fatalf("Cleanup = %v, want original repository path error", err)
	}
}

func TestManagedWorktreeAddReportsCancellation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, repo, _ := managedWorktreeFixture(t)
	ready := filepath.Join(t.TempDir(), "add-ready")
	worktreeWarningGit(t, "add-wait", ready)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		ws  *Workspace
		err error
	}
	done := make(chan result, 1)
	go func() {
		ws, err := p.Provision(ctx, ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "cancel-add", RepoURL: repo})
		done <- result{ws, err}
	}()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("Provision returned before add: %v", got.err)
		case <-ctx.Done():
			t.Fatal("Git add was not reached")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	got := <-done
	if got.ws == nil {
		t.Fatal("cancelled add lost durable allocation")
	}
	// Cleanup only lists/removes; the forwarding shim blocks add exclusively.
	if err := p.Cleanup(context.Background(), got.ws); err != nil {
		t.Errorf("cleanup cancelled allocation: %v", err)
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("Provision = %v, want context.Canceled", got.err)
	}
}

func TestManagedWorktreeRecordSchemaQuarantine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name       string
		version    int
		extra      bool
		diagnostic string
	}{
		{"future-version", WorktreeRecordVersion + 1, false, fmt.Sprintf("unsupported workspace record version %d", WorktreeRecordVersion+1)},
		{"unknown-version", 0, false, "unsupported workspace record version 0"},
		{"unknown-key-v1", 1, true, "unknown_field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, repo, _ := managedWorktreeFixture(t)
			ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "schema", RepoURL: repo})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			fields["version"] = tc.version
			if tc.extra {
				fields["unrecognized_policy"] = "retain"
			}
			changed, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, changed, 0600); err != nil {
				t.Fatal(err)
			}
			err = p.Cleanup(context.Background(), ws)
			if err == nil || !strings.Contains(err.Error(), "quarantin") || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("Cleanup = %v, want quarantine with %q", err, tc.diagnostic)
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatalf("quarantine lost tree: %v", err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(ws.RootDir), worktreeQuarantineFileName)); err != nil {
				t.Fatal(err)
			}
			backups, err := filepath.Glob(path + ".quarantine-*")
			if err != nil || len(backups) != 1 {
				t.Fatalf("quarantined record = %v, %v", backups, err)
			}
			saved, err := os.ReadFile(backups[0])
			if err != nil || string(saved) != string(changed) {
				t.Fatalf("quarantine changed record: %q, %v", saved, err)
			}
		})
	}
}

func TestManagedWorktreeAllocationSyncFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provisioner, repo, _ := managedWorktreeFixture(t)
	p := provisioner.(*managedWorktreeProvisioner)
	failure := errors.New("injected allocation directory sync failure")
	calls := 0
	var slot string
	p.syncGroup = func(group string) error {
		calls++
		if calls != 1 {
			return syncWorktreeDirectory(group)
		}
		entries, err := os.ReadDir(group)
		if err != nil {
			return err
		}
		if len(entries) != 1 {
			return fmt.Errorf("expected one allocation, got %d", len(entries))
		}
		slot = filepath.Join(group, entries[0].Name())
		return failure
	}
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "sync-failure", RepoURL: repo})
	if !errors.Is(err, failure) {
		t.Fatalf("Provision = %v, want injected sync failure", err)
	}
	if ws != nil {
		t.Fatalf("sync failure returned workspace: %+v", ws)
	}
	if slot == "" {
		t.Fatal("allocation sync was not reached")
	}
	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Errorf("failed allocation directory remains: %v", err)
	}
	if calls != 2 {
		t.Errorf("group sync calls = %d, want failed sync plus rollback sync", calls)
	}
}

// Managed sources must be project checkouts; a bare repository is refused.
func TestManagedWorktreeRefusesBareSource(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, repo, base := managedWorktreeFixture(t)
	bare := filepath.Join(t.TempDir(), "bare.git")
	worktreeCharacterizationGit(t, repo, "clone", "--bare", repo, bare)
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "bare-source", RepoURL: bare})
	if ws != nil || err == nil || !strings.Contains(err.Error(), "work tree") {
		t.Fatalf("bare Provision = (%+v, %v), want work-tree requirement", ws, err)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("bare source created managed base: %v", err)
	}
}

func TestManagedWorktreeFactoryCannotAcquireUnbound(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, repo, base := managedWorktreeFixture(t)
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(context.Background(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "factory", RepoURL: repo})
	if err == nil || ws != nil {
		t.Fatalf("unbound factory acquired workspace: %v,%v", ws, err)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("unbound factory created managed base: %v", err)
	}
}

func managedTestLease() *ManagedWorktreeLease {
	return &ManagedWorktreeLease{Ref: LeaseRef{Token: "fixture-token", Generation: "fixture-generation"}, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}
}

func TestManagedWorktreePrivateStoreReplacement(t *testing.T) {
	_, source, base := managedWorktreeFixture(t)
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{SourceRoot: source, BaseDir: base, Lease: managedTestLease(), PrivateStore: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ws, err := p.Provision(ctx, ProvisionOpts{RunID: "private", Lease: managedTestLease().Ref})
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(filepath.Dir(ws.RootDir), "private.git")
	original := store + ".original"
	if err := os.Rename(store, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkspaceReadiness(ctx, ws, managedTestLease().Ref, true); err == nil {
		t.Fatal("replacement accepted")
	}
	if err := p.Cleanup(ctx, ws); err == nil {
		t.Fatal("replacement removed")
	}
	if err := os.Remove(store); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, store); err != nil {
		t.Fatal(err)
	}
	if err := p.Cleanup(ctx, ws); err != nil {
		t.Fatal(err)
	}
}
