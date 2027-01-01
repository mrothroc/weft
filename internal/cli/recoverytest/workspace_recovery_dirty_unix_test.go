//go:build darwin || linux

package recoverytest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const dirtyResultWorkflow = `process: {name: dirty-result-fixture}
initial: work
states:
  - {name: work, executor_action: compose}
  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: work, to: [done]}
`

type dirtyResultFixture struct {
	source, output string
	row            workspaceRecoveryEntry
	db             *sql.DB
}

func runDirtyResultFixture(t *testing.T, workflow string, refuseDisposition bool) dirtyResultFixture {
	t.Helper()
	clifixture.IsolateRuntime(t)
	out := &bytes.Buffer{}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clifixture.Git(t, root, "init", "-q", "-b", "main")
	clifixture.SettingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/daemon.db*\n")
	clifixture.SettingsWrite(t, filepath.Join(root, "tracked"), "original\n")
	clifixture.SettingsWrite(t, filepath.Join(root, "binary"), "base\x00binary\n")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	// The flat (no-workflow) case else leaves .weft empty, which is not a
	// project; mark this fixture so run state resolves to its store.
	clifixture.SettingsWrite(t, filepath.Join(root, ".weft", "project-root"), "")
	if workflow != "" {
		clifixture.SettingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), workflow)
	}
	clifixture.Git(t, root, "add", ".")
	clifixture.Git(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "pi")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
while IFS= read -r line; do :; done
printf 'dirty\000bytes\377' > 'untracked binary'
printf 'staged\n' > tracked
printf 'stage\000binary\377' > binary
git add -- tracked binary
printf 'original\n' > tracked
`+executortest.PiStreamScript(executortest.PiSuccess("fixture complete")))
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("pi", pi.NewAdapterFactory(nil))
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "fixture", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	cmd := cli.DispatchForTest(testaccess.New(), t.Cleanup, mcp.DaemonToolDeps{
		ProjectRoot: root, ProcessResolver: resolver,
		Adhoc: &dispatch.AdhocDeps{
			RuntimeInputs: runtimepath.Capture(),
			Capabilities:  runcomposition.Capabilities{Gates: &clifixture.Gate{}, Prompts: worker.DefaultPromptContextExtractor()},
			EngineFactory: runcomposition.EngineFactoryFromRegistry(registry),
			WrapRunOnce: func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
				return func(ctx context.Context, input worker.RunInput) (worker.RunObservation, error) {
					return next(execproc.WithProcessIdentityProbe(ctx, clifixture.DirtyResultProbe{}), input)
				}
			},
			WrapSink: func(sink coreexec.EventSink) coreexec.EventSink {
				if refuseDisposition {
					return refuseDirtyDisposition{sink}
				}
				return sink
			},
		},
	}, false)
	cmd.SetContext(t.Context())
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"--placement", "adhoc", "--prompt", "Write the fixture result.", "--executor", "fixture", "--root", root})
	dispatchErr := cmd.Execute()
	var exit *cli.DispatchExitError
	var handled *coreexec.HandledRunError
	wantOutcome, wantCode := "failed", 5
	if refuseDisposition {
		wantOutcome, wantCode = "recovery_required", 7
	}
	if !errors.As(dispatchErr, &exit) || exit.Outcome != wantOutcome || exit.Code != wantCode ||
		!errors.As(dispatchErr, &handled) || handled.Reason != coreexec.WorkspaceResultUncommittedReason {
		t.Fatalf("expected %s (exit %d) for confirmed dirty-result Fail, got %v\n%s", wantOutcome, wantCode, dispatchErr, out)
	}
	if refuseDisposition {
		var recovery *coreexec.GateEvaluationRecoveryError
		if !errors.As(dispatchErr, &recovery) || !strings.Contains(recovery.Error(), "fixture refused inspection disposition") {
			t.Fatalf("expected inspection disposition refusal, got %v\n%s", dispatchErr, out)
		}
	}
	for _, line := range strings.Split(out.String(), "\n") {
		_, value, found := strings.Cut(line, " workspace=")
		if !found {
			continue
		}
		var path string
		if _, err := fmt.Sscanf(value, "%q", &path); err == nil {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				t.Fatalf("dirty tree was removed before operator action: %s\n%s", path, out)
			}
		}
	}
	list, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", root)
	if err != nil {
		t.Fatal(err)
	}
	var rows struct{ Entries []workspaceRecoveryEntry }
	if err := json.Unmarshal([]byte(list), &rows); err != nil || len(rows.Entries) != 1 {
		t.Fatalf("list=%s err=%v", list, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	row := rows.Entries[0]
	var drained int
	if err := db.QueryRow(`SELECT count(*) FROM adhoc_execution_drains d JOIN adhoc_grants g USING (lease_token)
WHERE g.run_id=? AND d.phase='drained' AND json_extract(d.drain_receipt,'$.joined')=1 AND json_extract(d.drain_receipt,'$.drain_known')=1`, row.RunID).Scan(&drained); err != nil || drained != 1 {
		t.Fatalf("expected one joined and drained launch, got %d, %v\n%s", drained, err, out)
	}
	if data, err := os.ReadFile(filepath.Join(row.Root, "untracked binary")); err != nil || string(data) != "dirty\x00bytes\xff" {
		t.Fatalf("dirty tree lost before operator action, data=%q err=%v", data, err)
	}
	return dirtyResultFixture{source: root, output: out.String(), row: row, db: db}
}

type refuseDirtyDisposition struct{ coreexec.EventSink }

func (sink refuseDirtyDisposition) Deliver(ctx context.Context, event coreexec.RunEvent) (coreexec.EventReceipt, error) {
	if event.Kind == "workspace_disposition" {
		return coreexec.EventReceipt{}, errors.New("fixture refused inspection disposition")
	}
	return sink.EventSink.Deliver(ctx, event)
}

func (f dirtyResultFixture) discard(t *testing.T) (adhoclease.WorkspaceDiscardResult, error) {
	t.Helper()
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), f.row.WorkspaceID, "--root", f.source, "--expected-record", f.row.RecordDigest, "--reason", "finished inspection")
	var result adhoclease.WorkspaceDiscardResult
	if err != nil {
		return result, err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "{") {
			if err := json.Unmarshal([]byte(line), &result); err != nil {
				t.Fatal(err)
			}
			return result, nil
		}
	}
	t.Fatalf("missing discard result: %s", out)
	return result, nil
}

func TestWorkspaceRecoveryDiscardTasklessDirtyResult(t *testing.T) {
	for _, tc := range []struct {
		name, workflow    string
		refuseDisposition bool
	}{{"flat", "", false}, {"workflow", dirtyResultWorkflow, false}, {"refused-disposition", "", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := runDirtyResultFixture(t, tc.workflow, tc.refuseDisposition)
			if !strings.Contains(f.output, `provider_terminal=confirmed report_kind="fail"`) ||
				(!tc.refuseDisposition && !strings.Contains(f.output, "outcome=failed exit_code=5")) {
				t.Fatalf("expected confirmed dirty-result Fail\n%s", f.output)
			}
			if strings.Contains(f.output, "result=validated") || strings.Contains(f.output, `state="done"`) {
				t.Fatalf("dirty run delivered successful result or state\n%s", f.output)
			}
			var total, fail int
			if err := f.db.QueryRow(`SELECT count(*),count(CASE WHEN kind='fail' AND state='confirmed' AND json_extract(payload,'$.value.reason')='WORKSPACE_RESULT_UNCOMMITTED' THEN 1 END)
FROM adhoc_operations WHERE run_id=? AND kind IN ('complete','fail','escalate')`, f.row.RunID).Scan(&total, &fail); err != nil || total != 1 || fail != 1 {
				t.Fatalf("terminal rows total=%d dirty fail=%d err=%v", total, fail, err)
			}
			if !f.row.Discardable || f.row.Reclaimable {
				t.Fatalf("expected discardable row, got %+v", f.row)
			}
			if tc.refuseDisposition && f.row.Disposition != coreexec.WorktreeRecoveryUnsettled {
				t.Fatalf("expected conservative disposition after failed write, got %q", f.row.Disposition)
			}
			if _, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), f.row.WorkspaceID, "--root", f.source, "--expected-record", f.row.RecordDigest, "--discard"); err == nil {
				t.Fatal("dirty checkout was reclaimable")
			}
			result, err := f.discard(t)
			if err != nil || !result.Discarded || !result.BranchRetained {
				t.Fatalf("discard result=%+v err=%v", result, err)
			}
			if _, err := os.Lstat(filepath.Dir(f.row.Root)); !os.IsNotExist(err) {
				t.Fatalf("discard left workspace metadata: %v", err)
			}
			if strings.Contains(clifixture.WorkspaceGit(t, f.source, "worktree", "list", "--porcelain"), f.row.Root) {
				t.Fatal("discard left Git registration")
			}
			if got, want := clifixture.WorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+f.row.Branch), clifixture.WorkspaceGit(t, f.source, "rev-parse", "HEAD"); got != want {
				t.Fatalf("retained branch head=%s, want %s", got, want)
			}
			if retry, err := f.discard(t); err != nil || !retry.Replayed || retry.Receipt != result.Receipt {
				t.Fatalf("exact retry=%+v err=%v", retry, err)
			}
		})
	}
}

func TestWorkspaceRecoveryDiscardPreservesDirtyEvidence(t *testing.T) {
	f := runDirtyResultFixture(t, "", false)
	witnessPath := prepareDiscardGitHook(t, `
if [ "$1" = -C ] && [ "$3" = worktree ] && [ "$4" = remove ]; then
    for archive in "$WEFT_RUNTIME_DIR"/workspace-recovery-evidence/*/*.zip; do
        [ -s "$archive" ] || continue
        printf '%s' "$archive" > "$WEFT_TEST_DISCARD_WITNESS"
    done
fi
`)
	index := clifixture.WorkspaceGit(t, f.row.Root, "ls-files", "--stage")
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(f.row.Root, "link")); err != nil {
		t.Fatal(err)
	}
	result, err := f.discard(t)
	if err != nil || !result.Discarded || result.Evidence == nil {
		t.Fatalf("discard did not preserve dirty evidence and settle: %+v, %v", result, err)
	}
	witness, err := os.ReadFile(witnessPath)
	if err != nil {
		t.Fatalf("evidence was not published before Git removal: %v", err)
	}
	if seen, err := filepath.EvalSymlinks(string(witness)); err != nil || seen != result.Evidence.Path {
		t.Fatalf("Git removal saw archive %q, want %q, err=%v", witness, result.Evidence.Path, err)
	}
	raw, err := os.ReadFile(result.Evidence.Path)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != result.Evidence.SHA256 {
		t.Fatalf("discard evidence archive digest mismatch: %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	members := map[string][]byte{}
	for _, member := range archive.File {
		r, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err := errors.Join(err, r.Close()); err != nil {
			t.Fatal(err)
		}
		members[member.Name] = data
	}
	var manifest struct {
		OperationID  string `json:"operation_id"`
		RunID        string `json:"run_id"`
		WorkspaceID  string `json:"workspace_id"`
		RecordDigest string `json:"record_digest"`
		Members      []struct {
			Name, Kind, SHA256 string
			PathBytes          []byte `json:"path_bytes"`
			Mode               uint32
			Size               int64
		}
		Git coreexec.WorkspaceResultRef
	}
	if err := json.Unmarshal(members["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	head := clifixture.WorkspaceGit(t, f.source, "rev-parse", "HEAD")
	if manifest.OperationID != result.Receipt.OperationID || manifest.RunID != f.row.RunID || manifest.WorkspaceID != f.row.WorkspaceID ||
		manifest.RecordDigest != f.row.RecordDigest || manifest.Git.HeadCommit != head || manifest.Git.BaseCommit != head {
		t.Fatalf("evidence identity mismatch: %+v", manifest)
	}
	untracked := map[string][]byte{}
	for _, member := range manifest.Members {
		data, ok := members[member.Name]
		if !ok || member.Size != int64(len(data)) || member.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
			t.Fatalf("invalid evidence member: %+v", member)
		}
		if member.Kind == "file" || member.Kind == "symlink" {
			if member.Mode == 0 {
				t.Fatalf("missing untracked mode: %+v", member)
			}
			untracked[string(member.PathBytes)] = data
		}
	}
	if len(untracked) != 2 || string(untracked["untracked binary"]) != "dirty\x00bytes\xff" ||
		filepath.Base(string(untracked["link"])) != "outside" {
		t.Fatalf("untracked evidence changed: %q", untracked)
	}
	if !bytes.Contains(members["staged.patch"], []byte("GIT binary patch")) {
		t.Fatal("staged binary change missing")
	}
	checkout := t.TempDir()
	clifixture.WorkspaceGit(t, f.source, "worktree", "add", "--detach", checkout)
	for _, patch := range []string{"staged.patch", "unstaged.patch"} {
		file := filepath.Join(t.TempDir(), patch)
		if err := os.WriteFile(file, members[patch], 0600); err != nil {
			t.Fatal(err)
		}
		if patch == "staged.patch" {
			clifixture.WorkspaceGit(t, checkout, "apply", "--index", file)
			if got := clifixture.WorkspaceGit(t, checkout, "ls-files", "--stage"); got != index {
				t.Fatalf("staged snapshot did not recover the original index:\n%s\n%s", got, index)
			}
		} else {
			clifixture.WorkspaceGit(t, checkout, "apply", file)
		}
	}
	data, err := os.ReadFile(filepath.Join(checkout, "tracked"))
	if err != nil || string(data) != "original\n" {
		t.Fatalf("unstaged reversal missing: %q %v", data, err)
	}
	var digest string
	if err := f.db.QueryRow(`SELECT json_extract(payload,'$.value.evidence.sha256') FROM adhoc_operations WHERE operation_id=? AND state='confirmed'`, result.Receipt.OperationID).Scan(&digest); err != nil || digest != result.Evidence.SHA256 {
		t.Fatalf("confirmed removal audit missing evidence digest: %s %v", digest, err)
	}
	if replay, err := f.discard(t); err != nil || replay.Evidence == nil || *replay.Evidence != *result.Evidence || replay.Receipt != result.Receipt {
		t.Fatalf("discard replay lost evidence: %+v %v", replay, err)
	}
}

func TestWorkspaceRecoveryDiscardRejectsIncompleteDirtyEvidence(t *testing.T) {
	for _, name := range []string{"oversize", "too-many-entries", "unsupported-filter", "replaced-archive"} {
		t.Run(name, func(t *testing.T) {
			f := runDirtyResultFixture(t, "", false)
			var barrier string
			switch name {
			case "oversize":
				path := filepath.Join(f.row.Root, "untracked binary")
				if err := os.Truncate(path, 64<<20+1); err != nil {
					t.Fatal(err)
				}
				barrier = "evidence exceeds 64 MiB"
			case "too-many-entries":
				for i := 0; i < 10000; i++ {
					if err := os.WriteFile(filepath.Join(f.row.Root, fmt.Sprintf("untracked-%05d", i)), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				barrier = "evidence exceeds 10,000 untracked entries"
			case "unsupported-filter":
				clifixture.WorkspaceGit(t, f.row.Root, "config", "filter.fixture.clean", "false")
				barrier = "executable Git clean or process filters are configured"
			case "replaced-archive":
				prepareDiscardGitHook(t, `
if [ "$1" = --no-optional-locks ]; then
    for archive in "$WEFT_RUNTIME_DIR"/workspace-recovery-evidence/*/*.zip; do
        [ -s "$archive" ] || continue
        printf 'replaced' > "$archive"
        printf '%s' "$archive" > "$WEFT_TEST_DISCARD_WITNESS"
    done
fi
`)
				barrier = "evidence archive digest changed"
			}
			_, err := f.discard(t)
			if _, statErr := os.Stat(f.row.Root); statErr != nil {
				t.Fatalf("discard removed the workspace without matching complete evidence: %v", statErr)
			}
			if got := clifixture.WorkspaceGit(t, f.row.Root, "worktree", "list", "--porcelain"); !strings.Contains(got, "worktree "+f.row.Root+"\n") {
				t.Fatal("discard removed the registration without matching complete evidence")
			}
			if got := clifixture.WorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+f.row.Branch); got == "" {
				t.Fatal("discard lost retained branch")
			}
			for _, want := range []string{barrier, "workspace remains retained and inspectable in place", f.row.Root, "Inspect the retained tree", "before retrying discard"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("discard diagnostic lacks %q: %v", want, err)
				}
			}
			var total, confirmed int
			if err := f.db.QueryRow(`SELECT count(*),count(CASE WHEN state='confirmed' THEN 1 END) FROM adhoc_operations WHERE run_id=? AND kind='reconcile'`, f.row.RunID).Scan(&total, &confirmed); err != nil || confirmed != 0 || (name != "replaced-archive" && total != 0) {
				t.Fatalf("capture refusal audit: total=%d confirmed=%d err=%v", total, confirmed, err)
			}
		})
	}
}

func prepareDiscardGitHook(t *testing.T, hook string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Private Git commands receive a minimal environment. Bind the test
	// paths in the shim so the same witness works for both Git environments.
	witness := filepath.Join(dir, "witness")
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'" }
	script := "#!/bin/sh\nset -eu\nWEFT_RUNTIME_DIR=" + quote(os.Getenv(runtimepath.Env)) +
		"\nWEFT_TEST_DISCARD_WITNESS=" + quote(witness) + "\n" + hook + "\nexec " + quote(git) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return witness
}

func TestWorkspaceRecoveryDiscardDirtyResultRequiresJoinedLaunch(t *testing.T) {
	f := runDirtyResultFixture(t, "", false)
	// The native observer can store a positive no-start receipt with phase
	// drained. That phase string alone cannot support post-engine discard.
	_, err := f.db.Exec(`UPDATE adhoc_execution_drains
SET drain_receipt=json(json_set(drain_receipt,'$.joined',json('false'),'$.not_started',json('true')))
WHERE lease_token=(SELECT lease_token FROM adhoc_grants WHERE run_id=?)`, f.row.RunID)
	if err != nil {
		t.Fatal(err)
	}
	list, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", f.source)
	if err != nil {
		t.Fatal(err)
	}
	const barrier = "dirty result requires a durable joined and drained launch"
	var rows struct{ Entries []workspaceRecoveryEntry }
	if err := json.Unmarshal([]byte(list), &rows); err != nil || len(rows.Entries) != 1 ||
		rows.Entries[0].Discardable || !strings.Contains(rows.Entries[0].Reason, barrier) {
		t.Fatalf("no-start proof was offered for dirty discard: %s (%v)", list, err)
	}
	if _, err := f.discard(t); err == nil || !strings.Contains(err.Error(), barrier) {
		t.Fatalf("discard accepted or misclassified no-start proof: %v", err)
	}
	if _, err := os.Stat(f.row.Root); err != nil {
		t.Fatalf("discard changed retained tree: %v", err)
	}
}
