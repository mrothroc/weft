package verification

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/gitutil"
)

const maxPolicyBytes = 64 << 10

func readPolicyFile(root, path string) ([]byte, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }() // read-only root handle; a close error cannot change the read result
	parent, err := dir.Lstat(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !parent.IsDir() {
		return nil, fmt.Errorf("%s: expected a directory for verification policy", filepath.Join(root, filepath.Dir(path)))
	}
	entry, err := dir.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !entry.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected a regular file", filepath.Join(root, path))
	}
	file, err := dir.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }() // read-only file; the data is already fully read and checked
	data, err := io.ReadAll(io.LimitReader(file, maxPolicyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPolicyBytes {
		return nil, fmt.Errorf("%s: verification policy exceeds %d bytes", filepath.Join(root, path), maxPolicyBytes)
	}
	return data, nil
}

// PolicyBindingError identifies a policy that cannot be bound to a result head.
type PolicyBindingError struct {
	Path string
	Head string
	Err  error
}

func (e *PolicyBindingError) Error() string {
	return fmt.Sprintf("%s: cannot bind verification policy to result head %s: %v", e.Path, e.Head, e.Err)
}

func (e *PolicyBindingError) Unwrap() error { return e.Err }

// LoadBoundPolicy resolves the same policy as an authoring check and binds any
// eligible declaration to the exact commit. The caller admits the checkout.
func LoadBoundPolicy(ctx context.Context, root, head string) (policy Policy, err error) {
	live, err := loadVerificationPolicy(root)
	if err != nil {
		return Policy{}, err
	}
	standaloneSelected := live.Source == standalonePolicyPath
	qualified := live.Environment != nil
	defer func() {
		if err == nil && qualified && !policy.bound {
			policy = Policy{}
			err = errors.New("verification environment differs from the committed plan")
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		if standaloneSelected {
			err = &PolicyBindingError{Path: filepath.Join(root, standalonePolicyPath), Head: head, Err: err}
		} else if qualified {
			err = &PolicyBindingError{Path: filepath.Join(root, workflowPolicyPath), Head: head, Err: err}
		} else if live.Source == workflowPolicyPath {
			// Binding is optional for legacy workflow plans and only qualifies a receipt.
			policy, err = live, nil
		}
	}()
	if !verificationOID(head) {
		return Policy{}, errors.New("verification requires a full result head object ID")
	}
	workflow, err := committedPolicyFile(ctx, root, head, workflowPolicyPath)
	if err != nil {
		return Policy{}, err
	}
	workflowPath := filepath.Join(root, workflowPolicyPath)
	block, err := workflowVerificationBlock(workflowPath, workflow)
	if err != nil {
		return Policy{}, err
	}
	if block != nil {
		qualified = qualified || hasEnvironment(block)
		if standaloneSelected {
			return Policy{}, fmt.Errorf("%s: verification policy differs from the committed plan", workflowPath)
		}
		committed, err := compileWorkflowPolicy(workflowPath, block)
		if err != nil {
			return Policy{}, err
		}
		committed.Source = workflowPolicyPath
		live.bound = (len(live.Commands) > 0 || live.qualifiedPrefix()) && reflect.DeepEqual(live, committed)
		return live, nil
	}

	standalone, err := committedPolicyFile(ctx, root, head, standalonePolicyPath)
	if err != nil {
		return Policy{}, err
	}
	if standalone == nil && !standaloneSelected {
		return live, nil
	}
	standaloneSelected = true
	for _, file := range []struct {
		path string
		data []byte
	}{{workflowPolicyPath, workflow}, {standalonePolicyPath, standalone}} {
		data, err := readPolicyFile(root, file.path)
		if err != nil {
			return Policy{}, err
		}
		if (data == nil) != (file.data == nil) || !bytes.Equal(data, file.data) {
			return Policy{}, fmt.Errorf("%s: verification policy differs from result head %s", filepath.Join(root, file.path), head)
		}
	}
	committed, err := compileStandalonePolicy(filepath.Join(root, standalonePolicyPath), standalone)
	committed.bound = err == nil
	return committed, err
}

func committedPolicyFile(ctx context.Context, root, head, path string) ([]byte, error) {
	entry, err := readBoundGit(ctx, root, "ls-tree", "-z", head, "--", path)
	if err != nil || entry == "" {
		return nil, err
	}
	meta, name, _ := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if name != path+"\x00" || len(fields) != 3 || fields[1] != "blob" ||
		(fields[0] != "100644" && fields[0] != "100755") {
		return nil, fmt.Errorf("%s: expected a regular file at %s", path, head)
	}
	data, err := readBoundGit(ctx, root, "cat-file", "blob", fields[2])
	if err != nil {
		return nil, err
	}
	if len(data) > maxPolicyBytes && path == standalonePolicyPath {
		return nil, fmt.Errorf("%s: verification policy exceeds %d bytes", path, maxPolicyBytes)
	}
	return []byte(data), nil
}

func readBoundGit(ctx context.Context, root string, args ...string) (string, error) {
	// Use the gate's Git query path even when the caller carries a launch collector.
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	argv, env := localGitSettings(args)
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Dir, cmd.Env = root, env
	return gitutil.RunGitCommand(cmd)
}

func checkBoundCheckout(ctx context.Context, root string, ref executor.WorkspaceResultRef) error {
	out, err := readBoundGit(ctx, root, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "HEAD^{commit}", "--symbolic-full-name", "HEAD")
	if err != nil {
		return err
	}
	identity := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(identity) != 4 || identity[0] != root || identity[1] != ref.RepositoryCommonDir ||
		identity[2] != ref.HeadCommit || identity[3] != ref.Branch {
		return fmt.Errorf("verification checkout differs from result head %s", ref.HeadCommit)
	}
	dirty, err := readBoundGit(ctx, root, "status", "--porcelain=v1", "--untracked-files=no", "--ignore-submodules=none")
	if err != nil {
		return err
	}
	if dirty != "" {
		return fmt.Errorf("verification checkout has tracked changes at result head %s", ref.HeadCommit)
	}
	return nil
}
