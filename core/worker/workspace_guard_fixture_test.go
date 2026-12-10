package worker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

var contractTemplate struct {
	once                    sync.Once
	root                    string
	ws                      *executor.Workspace
	record                  executor.WorktreeRecord
	err                     error
	copies                  atomic.Int32
	repoTree, workspaceTree []contractTemplateEntry
}

func TestMain(m *testing.M) {
	// Apple's /usr/bin/git is a developer-tool launcher. Select its own Git
	// implementation once, rather than repeating launcher discovery per query.
	// Honor all explicitly selected alternate Git executables and test shims.
	if runtime.GOOS == "darwin" {
		if selected, err := exec.LookPath("git"); err == nil && selected == "/usr/bin/git" {
			if out, err := exec.Command(selected, "--exec-path").Output(); err == nil {
				candidate := filepath.Join(filepath.Dir(filepath.Dir(strings.TrimSpace(string(out)))), "bin", "git")
				original, originalErr := exec.Command(selected, "--version").Output()
				actual, actualErr := exec.Command(candidate, "--version").Output()
				if originalErr == nil && actualErr == nil && string(original) == string(actual) {
					if err := os.Setenv("PATH", filepath.Dir(candidate)+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
						fmt.Fprintln(os.Stderr, err)
						os.Exit(1)
					}
				}
			}
		}
	}
	rc := m.Run()
	if contractTemplate.root != "" {
		fmt.Fprintf(os.Stderr, "managed lifecycle fixture: 1 Git template, %d private copies\n", contractTemplate.copies.Load())
		if err := os.RemoveAll(contractTemplate.root); err != nil {
			fmt.Fprintln(os.Stderr, err)
			if rc == 0 {
				rc = 1
			}
		}
	}
	os.Exit(rc)
}

// Build one real allocation, then copy its immutable Git metadata into independent
// private repositories. Lifecycle cases still traverse production admission and
// attempt guards; actual provisioning/teardown is covered by dedicated tests.
func buildContractTemplate() {
	root, err := os.MkdirTemp("", "weft-guard-template-")
	if err != nil {
		contractTemplate.err = err
		return
	}
	contractTemplate.root = root
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		contractTemplate.err = err
		return
	}
	contractTemplate.root = root
	repo := filepath.Join(root, "repo")
	if err = os.Mkdir(repo, 0700); err == nil {
		err = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("evidence\n"), 0600)
	}
	if err != nil {
		contractTemplate.err = err
		return
	}
	emptyTemplate := filepath.Join(root, "empty-template")
	if err := os.Mkdir(emptyTemplate, 0700); err != nil {
		contractTemplate.err = err
		return
	}
	for _, args := range [][]string{{"init", "-q", "--template=" + emptyTemplate}, {"add", ".gitignore"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "fixture"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+root, "GIT_CONFIG_GLOBAL="+filepath.Join(root, "absent-config"), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			contractTemplate.err = fmt.Errorf("template Git: %w\n%s", err, out)
			return
		}
	}
	ref := executor.LeaseRef{Token: "fixture-template", Generation: "1"}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(root, "managed"), SourceRoot: repo, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		contractTemplate.err = err
		return
	}
	ws, err := p.Provision(context.Background(), executor.ProvisionOpts{RunID: "fixture-run", Lease: ref, TaskID: "fixture-template", RepoURL: repo})
	if err != nil {
		contractTemplate.err = err
		return
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if err == nil {
		err = json.Unmarshal(data, &contractTemplate.record)
	}
	contractTemplate.ws, contractTemplate.err = ws, err
	if err == nil {
		contractTemplate.repoTree, err = readContractTree(ws.RepoURL)
	}
	if err == nil {
		contractTemplate.workspaceTree, err = readContractTree(ws.RootDir)
	}
	contractTemplate.err = err
}

// The immutable template is read once. Each case writes its own files from
// these bytes, avoiding hundreds of repeated source walks/stat/open/read calls.
type contractTemplateEntry struct {
	path string
	mode os.FileMode
	data []byte
	dir  bool
}

func readContractTree(source string) ([]contractTemplateEntry, error) {
	var entries []contractTemplateEntry
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := contractTemplateEntry{path: rel, mode: info.Mode().Perm(), dir: entry.IsDir()}
		if !entry.IsDir() {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("nonregular template entry %s", path)
			}
			// #nosec G122 G703 -- Read only the immutable test-owned Git template.
			item.data, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}
		entries = append(entries, item)
		return nil
	})
	return entries, err
}
func copyContractTree(entries []contractTemplateEntry, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	for _, item := range entries {
		to := filepath.Join(target, item.path)
		if item.dir {
			if err := os.Mkdir(to, item.mode); err != nil {
				return err
			}
		} else {
			// #nosec G703 -- Known template-relative paths beneath a private case directory.
			if err := os.WriteFile(to, item.data, item.mode); err != nil {
				return err
			}
		}
	}
	return nil
}

type contractCopyProvider struct {
	mu      sync.Mutex
	ws      *executor.Workspace
	record  executor.WorktreeRecord
	base    string
	ref     executor.LeaseRef
	cadence time.Duration
	anchor  time.Time
	writer  executor.LeaseWorkspaceProvisioner
}

// Lost-before-admission rows never need material. Defer copying until the
// acknowledged acquisition actually scopes a provider.
type contractLazyProvider struct {
	executor.LeaseWorkspaceProvisioner
	t *testing.T
}

func (p contractLazyProvider) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	return materializeContractProvider(p.t).ScopeManagedLease(ref, cadence, anchor)
}
func newGuardContractManagedProvider(t *testing.T) executor.LeaseWorkspaceProvisioner {
	return contractLazyProvider{t: t}
}
func materializeContractProvider(t *testing.T) executor.LeaseWorkspaceProvisioner {
	t.Helper()
	contractTemplate.once.Do(buildContractTemplate)
	if contractTemplate.err != nil {
		t.Fatal(contractTemplate.err)
	}
	root, err := os.MkdirTemp("", "weft-guard-copy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	common := filepath.Join(repo, ".git")
	ws := executor.Workspace{ID: contractTemplate.ws.ID, Mode: contractTemplate.ws.Mode}
	base := filepath.Join(root, "managed")
	ws.RootDir = filepath.Join(base, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(common)))), ws.ID, "tree")
	ws.RepoURL = repo
	if err := copyContractTree(contractTemplate.repoTree, repo); err != nil {
		t.Fatal(err)
	}
	if err := copyContractTree(contractTemplate.workspaceTree, ws.RootDir); err != nil {
		t.Fatal(err)
	}
	// Rewrite the two absolute Git links, leaving objects, refs, index and HEAD intact.
	marker, err := os.ReadFile(filepath.Join(ws.RootDir, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	gitdir := strings.TrimSpace(strings.TrimPrefix(string(marker), "gitdir: "))
	rel, err := filepath.Rel(filepath.Join(contractTemplate.ws.RepoURL, ".git"), gitdir)
	if err != nil {
		t.Fatal(err)
	}
	gitdir = filepath.Join(common, rel)
	for path, data := range map[string]string{filepath.Join(ws.RootDir, ".git"): "gitdir: " + gitdir + "\n", filepath.Join(gitdir, "gitdir"): filepath.Join(ws.RootDir, ".git") + "\n"} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	record := contractTemplate.record
	record.RootDir, record.CommonDir, record.SourceRoot = ws.RootDir, common, repo
	// The copied record and Git metadata describe a complete managed allocation.
	// Provision attaches its delivery identity after binding the case lease.
	contractTemplate.copies.Add(1)
	return &contractCopyProvider{ws: &ws, record: record, base: base}
}

func (p *contractCopyProvider) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	writer, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		BaseDir: p.base, SourceRoot: p.ws.RepoURL,
		Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: cadence, ServerTime: anchor},
	})
	if err != nil {
		return nil, err
	}
	p.ref, p.cadence, p.anchor = ref, cadence, anchor
	p.writer = writer.(executor.LeaseWorkspaceProvisioner)
	return p, nil
}
func (p *contractCopyProvider) writeRecord() error {
	data, err := json.Marshal(p.record)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(p.ws.RootDir), ".fixture-record-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(filepath.Dir(p.ws.RootDir), "record.json"))
}
func (p *contractCopyProvider) Provision(_ context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if opts.Lease != p.ref {
		return nil, fmt.Errorf("foreign fixture acquisition")
	}
	p.ws.TaskID = opts.TaskID
	p.ws.RunID = opts.RunID
	p.record.RunID = opts.RunID
	p.record.TaskID, p.record.LeaseToken, p.record.LeaseGeneration = opts.TaskID, p.ref.Token, p.ref.Generation
	p.record.HeartbeatInterval, p.record.LastRenewalServerTime = p.cadence, p.anchor
	p.ws.ManagedIdentity = &executor.ManagedWorkspaceIdentity{RunID: opts.RunID, WorkspaceID: p.ws.ID, RootDir: p.ws.RootDir, RepositoryCommonDir: p.record.CommonDir, Branch: "refs/heads/" + p.record.Branch, BaseCommit: p.record.BaseCommit, Lease: p.ref}
	return p.ws, p.writeRecord()
}
func (*contractCopyProvider) VerifiesTeardown() {}
func (p *contractCopyProvider) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	cmd := exec.CommandContext(ctx, "git", "-C", ws.RepoURL, "worktree", "remove", "--force", "--", ws.RootDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("fixture teardown: %w\n%s", err, out)
	}
	return os.RemoveAll(filepath.Dir(ws.RootDir))
}
func (p *contractCopyProvider) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	return p.writer.RecordWorkspaceDisposition(ctx, ws, value)
}
func (p *contractCopyProvider) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, now time.Time) error {
	return p.writer.RecordWorkspaceRenewal(ctx, ws, ref, now)
}
