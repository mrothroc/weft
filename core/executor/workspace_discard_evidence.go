package executor

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/gitcompat"
)

const (
	MaxWorkspaceDiscardEvidenceBytes = 64 << 20
	maxDiscardUntrackedEntries       = 10000
)

var (
	ErrWorkspaceDiscardEvidence = errors.New("workspace discard evidence incomplete")
	errDiscardEvidenceSize      = errors.New("evidence exceeds 64 MiB")
)

// WorkspaceDiscardEvidence identifies the same archive pinned by the durable
// discard intent. The opener must read from the authority's confined store.
type WorkspaceDiscardEvidence struct {
	OperationID string
	SHA256      string
	Open        func() (io.ReadCloser, error)
}

type discardEvidenceManifest struct {
	Version      int                `json:"version"`
	OperationID  string             `json:"operation_id"`
	RunID        string             `json:"run_id"`
	WorkspaceID  string             `json:"workspace_id"`
	RecordDigest string             `json:"record_digest"`
	Result       WorkspaceResultRef `json:"git"`
	Members      []discardMember    `json:"members"`
}

type discardMember struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	PathBytes []byte `json:"path_bytes,omitempty"`
	Mode      uint32 `json:"mode,omitempty"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

type discardEvidenceBudget struct {
	io.Writer
	remaining int64
	exceeded  bool
}

func (w *discardEvidenceBudget) Write(data []byte) (int, error) {
	if int64(len(data)) > w.remaining {
		w.exceeded = true
		return 0, errDiscardEvidenceSize
	}
	n, err := w.Writer.Write(data)
	w.remaining -= int64(n)
	return n, err
}

// WriteManagedWorktreeDiscardEvidence captures an exact, read-only snapshot.
// The caller holds its recovery and maintenance authority while archiving.
func WriteManagedWorktreeDiscardEvidence(ctx context.Context, record WorktreeRecord, ref WorkspaceResultRef, operationID string, dest io.Writer) error {
	unlockRepo, err := lockWorktreeCommonDirectory(ctx, record.CommonDir)
	if err != nil {
		return err
	}
	defer unlockRepo()
	unlockRecord, err := lockWorktreeRecordDirectory(ctx, record.CommonDir, record.WorkspaceID)
	if err != nil {
		return err
	}
	defer unlockRecord()
	fresh, err := readWorktreeRecord(filepath.Join(filepath.Dir(record.RootDir), worktreeRecordFileName))
	if err != nil {
		return err
	}
	if !fresh.Equal(&record) || WorktreeRecordActivityStale(record.RootDir) {
		return errors.New("workspace record or activity changed before evidence capture")
	}
	return writeDiscardEvidenceLocked(ctx, record, ref, operationID, dest)
}

func verifyWorkspaceDiscardEvidence(ctx context.Context, record WorktreeRecord, ref WorkspaceResultRef, evidence WorkspaceDiscardEvidence) error {
	current := sha256.New()
	if err := writeDiscardEvidenceLocked(ctx, record, ref, evidence.OperationID, current); err != nil {
		return errors.Join(ErrWorkspaceDiscardEvidence, err)
	}
	if hex.EncodeToString(current.Sum(nil)) != evidence.SHA256 {
		return errors.Join(ErrWorkspaceDiscardEvidence, errors.New("checkout changed since evidence capture"))
	}
	if err := verifyDiscardEvidenceArchive(evidence); err != nil {
		return errors.Join(ErrWorkspaceDiscardEvidence, err)
	}
	return nil
}

func verifyDiscardEvidenceArchive(evidence WorkspaceDiscardEvidence) error {
	if evidence.Open == nil {
		return errors.New("evidence archive is unavailable")
	}
	file, err := evidence.Open()
	if err != nil {
		return err
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(file, MaxWorkspaceDiscardEvidenceBytes+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if n > MaxWorkspaceDiscardEvidenceBytes || hex.EncodeToString(sum.Sum(nil)) != evidence.SHA256 {
		return errors.New("evidence archive digest changed")
	}
	return nil
}

func writeDiscardEvidenceLocked(ctx context.Context, record WorktreeRecord, ref WorkspaceResultRef, operationID string, dest io.Writer) error {
	if err := checkDiscardEvidenceCheckout(ctx, record, ref); err != nil {
		return err
	}
	output := &discardEvidenceBudget{Writer: dest, remaining: MaxWorkspaceDiscardEvidenceBytes}
	archive := zip.NewWriter(output)
	manifest := discardEvidenceManifest{
		Version: 1, OperationID: operationID, RunID: record.RunID, WorkspaceID: record.WorkspaceID,
		RecordDigest: ManagedWorktreeRecordDigest(record), Result: ref,
	}
	appendMember := func(member discardMember, copyContent func(io.Writer) error) error {
		target, err := archive.CreateHeader(&zip.FileHeader{Name: member.Name, Method: zip.Store})
		if err != nil {
			return err
		}
		sum := sha256.New()
		memberOutput := &discardEvidenceBudget{Writer: io.MultiWriter(target, sum), remaining: MaxWorkspaceDiscardEvidenceBytes}
		if err := copyContent(memberOutput); err != nil {
			if output.exceeded || memberOutput.exceeded {
				return errDiscardEvidenceSize
			}
			return err
		}
		member.Size = MaxWorkspaceDiscardEvidenceBytes - memberOutput.remaining
		member.SHA256 = hex.EncodeToString(sum.Sum(nil))
		manifest.Members = append(manifest.Members, member)
		return nil
	}
	for _, patch := range []struct {
		name string
		args []string
	}{{"staged.patch", []string{"--cached", ref.HeadCommit}}, {"unstaged.patch", nil}} {
		if err := checkDiscardDiffKinds(ctx, record.RootDir, patch.args); err != nil {
			return err
		}
		if err := appendMember(discardMember{Name: patch.name, Kind: "git-diff-binary"}, func(out io.Writer) error {
			return runDiscardGit(ctx, record.RootDir, out, discardDiffArgs([]string{"--binary", "--full-index"}, patch.args)...)
		}); err != nil {
			return err
		}
	}
	paths, err := discardGitOutput(ctx, record.RootDir, "ls-files", "-z", "--others", "--exclude-standard", "--")
	if err != nil {
		return err
	}
	count := bytes.Count(paths, []byte{0})
	if count > maxDiscardUntrackedEntries {
		return errors.New("evidence exceeds 10,000 untracked entries")
	}
	for i := 0; len(paths) != 0; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry, rest, found := bytes.Cut(paths, []byte{0})
		if !found || len(entry) == 0 {
			return errors.New("incomplete untracked path inventory")
		}
		member := discardMember{Name: fmt.Sprintf("untracked/%05d", i), PathBytes: entry}
		err := readDiscardUntracked(record.RootDir, member, appendMember)
		if err != nil {
			return err
		}
		paths = rest
	}
	if err := checkDiscardEvidenceCheckout(ctx, record, ref); err != nil {
		return err
	}
	target, err := archive.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Store})
	if err != nil {
		return err
	}
	if err := json.NewEncoder(target).Encode(manifest); err != nil {
		return err
	}
	return archive.Close()
}

func checkDiscardEvidenceCheckout(ctx context.Context, record WorktreeRecord, ref WorkspaceResultRef) error {
	if ref.RepositoryCommonDir != record.CommonDir || ref.Branch != "refs/heads/"+record.Branch || ref.BaseCommit != record.BaseCommit {
		return errors.New("evidence base or branch differs from the managed record")
	}
	// Older Git can fetch promised objects while resolving commits or diffing.
	if err := checkDiscardGitLazyFetch(ctx, record.RootDir); err != nil {
		return err
	}
	checkout, err := inspectManagedCheckout(ctx, record.RootDir, record.executionDir(), ref.Branch, ref.BaseCommit, true,
		func(ctx context.Context, root string, args ...string) (string, error) {
			raw, err := discardGitOutput(ctx, root, args...)
			return strings.TrimSuffix(string(raw), "\n"), err
		})
	if err != nil {
		return err
	}
	if checkout.head != ref.HeadCommit {
		return errors.New("evidence checkout HEAD changed")
	}
	// Git's worktree diff may run configured clean/process filters even when
	// external diff and textconv are disabled.
	var filters discardEvidenceBudget
	filters.Writer, filters.remaining = io.Discard, MaxWorkspaceDiscardEvidenceBytes
	err = runDiscardGit(ctx, record.RootDir, &filters, "config", "--name-only", "--get-regexp", `^filter\..*\.(clean|process)$`)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && filters.remaining == MaxWorkspaceDiscardEvidenceBytes {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("executable Git clean or process filters are configured")
}

func checkDiscardGitLazyFetch(ctx context.Context, root string) error {
	cmd := discardGitCommand(ctx, root)
	if cmd.Err != nil {
		return cmd.Err
	}
	if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
		return err
	}
	supported, err := gitcompat.Supports(ctx, cmd.Path, root, cmd.Env, gitcompat.LazyFetchEnvVersion)
	if err != nil || supported {
		return err
	}
	config, err := discardGitOutput(ctx, root, "config", "--includes", "--local", "--list")
	if err != nil {
		return err
	}
	if hasPromisorConfig(string(config)) {
		return errors.Join(ErrWorkspaceDiscardEvidence, errors.New("promised objects require Git 2.45 for local-only discard evidence"))
	}
	return nil
}

func discardDiffArgs(format, comparison []string) []string {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--ignore-submodules=none", "--submodule=short", "--src-prefix=a/", "--dst-prefix=b/"}
	args = append(args, format...)
	args = append(args, comparison...)
	return append(args, "--")
}

func checkDiscardDiffKinds(ctx context.Context, root string, comparison []string) error {
	raw, err := discardGitOutput(ctx, root, discardDiffArgs([]string{"--raw", "-z"}, comparison)...)
	if err != nil {
		return err
	}
	for len(raw) != 0 {
		header, rest, first := bytes.Cut(raw, []byte{0})
		name, remaining, second := bytes.Cut(rest, []byte{0})
		fields := bytes.Fields(header)
		if !first || !second || len(name) == 0 || len(fields) != 5 || len(fields[4]) == 0 {
			return errors.New("incomplete Git diff inventory")
		}
		if string(fields[0]) == ":160000" || string(fields[1]) == "160000" {
			return errors.New("submodule changes require independent preservation")
		}
		if fields[4][0] == 'U' {
			return errors.New("unresolved index conflicts require independent preservation")
		}
		raw = remaining
	}
	return nil
}

func discardGitOutput(ctx context.Context, root string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	limit := &discardEvidenceBudget{Writer: &out, remaining: MaxWorkspaceDiscardEvidenceBytes}
	err := runDiscardGit(ctx, root, limit, args...)
	if limit.exceeded {
		return nil, errDiscardEvidenceSize
	}
	return out.Bytes(), err
}

func discardGitCommand(ctx context.Context, root string, args ...string) *exec.Cmd {
	prefix := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-C", root}
	cmd := exec.CommandContext(ctx, "git", append(prefix, args...)...)
	for _, field := range os.Environ() {
		key, _, _ := strings.Cut(field, "=")
		if !strings.HasPrefix(key, "GIT_") || key == "GIT_CONFIG_GLOBAL" || key == "GIT_CONFIG_SYSTEM" || key == "GIT_CONFIG_NOSYSTEM" {
			cmd.Env = append(cmd.Env, field)
		}
	}
	cmd.Env = localOnlyGitEnv(cmd.Env)
	return cmd
}

func runDiscardGit(ctx context.Context, root string, out io.Writer, args ...string) error {
	cmd := discardGitCommand(ctx, root, args...)
	if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
		return err
	}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("git %s for discard evidence: %w", args[0], err)
	}
	return nil
}
