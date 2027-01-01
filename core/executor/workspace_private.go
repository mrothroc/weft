package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/gitcompat"
)

func (r WorktreeRecord) executionDir() string {
	if r.PrivateStore {
		return filepath.Join(filepath.Dir(r.RootDir), "execution.git")
	}
	return r.CommonDir
}

func (id *ManagedWorkspaceIdentity) executionDir() string {
	return WorktreeRecord{PrivateStore: id.privateStore, RootDir: id.RootDir, CommonDir: id.RepositoryCommonDir}.executionDir()
}

type privateGitKey struct{}

func privateEnv() []string {
	env := []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0"}
	for _, name := range []string{"PATH", "TMPDIR", "LANG", "SYSTEMROOT"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

func privateGit(ctx context.Context, root string, args ...string) (string, error) {
	cmd := snapshotGitCommand(ctx, root, args...)
	cmd.Env = append(privateEnv(), "GIT_GRAFT_FILE="+os.DevNull)
	raw, err := runSnapshotGit(ctx, cmd, nil, args[0])
	return strings.TrimSuffix(string(raw), "\n"), err
}

// Transfer a pinned graph, without configuring a source remote, alternates or
// hardlinks. Both commands must succeed before any ref may name the objects.
func transferPack(ctx context.Context, from, to, tip, exclude string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pack := snapshotGitCommand(ctx, from, "pack-objects", "--stdout", "--revs")
	index := snapshotGitCommand(ctx, to, "index-pack", "--stdin", "--strict")
	pack.Env, index.Env = append(privateEnv(), "GIT_GRAFT_FILE="+os.DevNull), privateEnv()
	for _, cmd := range []*exec.Cmd{pack, index} {
		if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
			return err
		}
	}
	revisions := tip + "\n"
	if exclude != "" {
		revisions += "^" + exclude + "\n"
	}
	pack.Stdin = strings.NewReader(revisions)
	stream, err := pack.StdoutPipe()
	if err != nil {
		return err
	}
	index.Stdin = stream
	if err = pack.Start(); err != nil {
		return err
	}
	err = index.Run()
	if err != nil {
		cancel()
	}
	_ = stream.Close()
	if err = errors.Join(err, pack.Wait()); err != nil {
		return fmt.Errorf("local Git object transfer: %w", err)
	}
	return nil
}

// Persist directory ownership before writing Git data. A partially allocated
// slot can contain an unrecorded empty directory, never an unrecorded clone.
func (p *managedWorktreeProvisioner) allocatePrivate(r *WorktreeRecord, path string) error {
	for _, repo := range r.privatePaths() {
		if err := os.Mkdir(repo.path, 0700); err != nil {
			return err
		}
		id, err := privateDirectoryID(repo.path)
		if err != nil {
			return err
		}
		*repo.id = id
		if err := p.persistRecord(path, *r); err != nil {
			return err
		}
	}
	return nil
}

type privatePath struct {
	path string
	id   *string
}

func (r *WorktreeRecord) privatePaths() []privatePath {
	return []privatePath{{filepath.Join(filepath.Dir(r.RootDir), "private.git"), &r.StoreID}, {r.executionDir(), &r.ExecutionID}}
}

func (r *WorktreeRecord) verifyPrivateDirs() error {
	if !r.PrivateStore {
		return nil
	}
	for _, repo := range r.privatePaths() {
		id, err := privateDirectoryID(repo.path)
		if err != nil || id != *repo.id {
			return errors.New("private repository identity changed")
		}
	}
	return nil
}

func (id *ManagedWorkspaceIdentity) verifyPrivateLayout(ctx context.Context) error {
	r := WorktreeRecord{PrivateStore: true, RootDir: id.RootDir, StoreID: id.storeID, ExecutionID: id.executionID}
	if err := r.verifyPrivateDirs(); err != nil {
		return err
	}
	store := filepath.Join(filepath.Dir(id.RootDir), "private.git")
	gitDir, common, err := inspectCheckoutGitDirectories(ctx, store, privateGit)
	if err != nil || gitDir != store || common != store {
		return errors.Join(errors.New("private store Git directory mismatch"), err)
	}
	if bare, err := privateGit(ctx, store, "rev-parse", "--is-bare-repository"); err != nil || bare != "true" {
		return errors.New("private store is not a bare repository")
	}
	return nil
}

func (r WorktreeRecord) createPrivate(ctx context.Context, name, email string) error {
	slot := filepath.Dir(r.RootDir)
	store := filepath.Join(slot, "private.git")
	repo := r.executionDir()
	format, err := privateGit(ctx, r.SourceRoot, "rev-parse", "--show-object-format", "--is-shallow-repository")
	if err != nil || (format != "sha1\nfalse" && format != "sha256\nfalse") {
		return errors.New("private store requires complete source history")
	}
	config, err := privateGit(ctx, r.SourceRoot, "config", "--local", "--includes", "--list")
	if err != nil || hasPromisorConfig(config) {
		return errors.New("private store requires local objects")
	}
	if _, err := os.Lstat(filepath.Join(r.CommonDir, "info", "grafts")); !os.IsNotExist(err) {
		return errors.New("private store requires ungrafted source history")
	}
	if _, err = privateGit(ctx, slot, "init", "--bare", "--template=", "--initial-branch=seed", "--object-format="+strings.Split(format, "\n")[0], store); err != nil {
		return err
	}
	if err = transferPack(ctx, r.SourceRoot, store, r.BaseCommit, ""); err != nil {
		return err
	}
	if _, err = privateGit(ctx, store, "update-ref", "refs/heads/seed", r.BaseCommit, ""); err != nil {
		return err
	}
	args := []string{"clone", "--bare", "--no-local", "--template="}
	if name != "" {
		args = append(args, "--config", "user.name="+name, "--config", "user.email="+email)
	}
	if _, err = privateGit(ctx, slot, append(args, "--", store, repo)...); err != nil {
		return err
	}
	if _, err = privateGit(ctx, repo, "config", "core.logAllRefUpdates", "true"); err != nil {
		return err
	}
	if _, err = privateGit(ctx, repo, "worktree", "add", "-b", r.Branch, "--", r.RootDir, r.BaseCommit); err != nil {
		return err
	}
	_, err = privateGit(ctx, r.SourceRoot, "update-ref", "--no-deref", "refs/heads/"+r.Branch, r.BaseCommit, "")
	return err
}

// Require an unoccupied, direct source ref even when the engine left HEAD
// unchanged. The source repository can have unrelated attached worktrees.
func verifyPrivateSourceRef(ctx context.Context, common, branch, head string) error {
	line, err := privateGit(ctx, common, "for-each-ref", "--format=%(refname) %(objectname) %(symref) %(worktreepath)", "--", branch)
	if err != nil || line != branch+" "+head+"  " {
		return errors.New("private lease source ref changed or checked out")
	}
	return nil
}

// BindPrivateDelivery installs the host grant fence on this acquisition only.
// The captured source and prior tip never come from engine output.
func (w *Workspace) BindPrivateDelivery(guard func(context.Context, func(context.Context) error) error) {
	if w == nil || w.ManagedIdentity == nil || !w.ManagedIdentity.privateStore {
		return
	}
	acquisition := *w
	id := *w.ManagedIdentity
	acquisition.ManagedIdentity = &id
	previous := id.BaseCommit
	w.ManagedIdentity.syncTip = func(ctx context.Context) error {
		return guard(ctx, func(ctx context.Context) error {
			unlock, err := lockWorktreeCommonDirectory(ctx, id.RepositoryCommonDir)
			if err != nil {
				return err
			}
			defer unlock()
			record, err := managedWorkspaceIdentity(&acquisition, id.Lease)
			if err != nil {
				return err
			}
			if record.RunID != id.RunID || record.CommonDir != id.RepositoryCommonDir || record.RootDir != id.RootDir || record.ExecutionID != id.executionID || record.StoreID != id.storeID || record.ExternalEffect.Status != "unchanged" {
				return errors.New("private delivery acquisition changed")
			}
			if err := id.verifyPrivateLayout(ctx); err != nil {
				return err
			}
			checkout, err := inspectManagedCheckout(ctx, id.RootDir, id.executionDir(), id.Branch, id.BaseCommit, true, privateGit)
			if err != nil {
				return err
			}
			if err := verifyPrivateSourceRef(ctx, id.RepositoryCommonDir, id.Branch, previous); err != nil {
				return err
			}
			if checkout.head == previous {
				return nil
			}
			if _, err = privateGit(ctx, id.executionDir(), "merge-base", "--is-ancestor", id.BaseCommit, checkout.head); err != nil {
				return err
			}
			if err = transferPack(ctx, id.executionDir(), id.RepositoryCommonDir, checkout.head, id.BaseCommit); err != nil {
				return err
			}
			if err := verifyPrivateSourceRef(ctx, id.RepositoryCommonDir, id.Branch, previous); err != nil {
				return err
			}
			if err = CheckRunAuthority(ctx, nil); err != nil {
				return err
			}
			if _, err = privateGit(ctx, id.RepositoryCommonDir, "update-ref", "--no-deref", id.Branch, checkout.head, previous); err != nil {
				return err
			}
			if err := verifyPrivateSourceRef(ctx, id.RepositoryCommonDir, id.Branch, checkout.head); err != nil {
				return err
			}
			previous = checkout.head
			return nil
		})
	}
}

func (r *WorktreeRecord) removePrivateRepos(dir string) (err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	for _, repo := range r.privatePaths() {
		name := filepath.Base(repo.path)
		id, err := privateDirectoryID(repo.path)
		if os.IsNotExist(err) {
			continue
		}
		if *repo.id == "" && r.State == worktreeRecordAllocating {
			if err := root.Remove(name); err != nil {
				return err
			}
			continue
		}
		if err != nil || id != *repo.id {
			return errors.New("private repository replaced")
		}
		entries, err := os.ReadDir(filepath.Join(dir, name, "worktrees"))
		if len(entries) > 0 || err != nil && !os.IsNotExist(err) {
			return errors.New("private repository still has worktrees")
		}
		if err = root.RemoveAll(name); err != nil {
			return err
		}
	}
	return syncWorktreeDirectory(dir)
}
