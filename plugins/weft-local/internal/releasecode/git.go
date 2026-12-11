package releasecode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewbudget"
)

func MaxBytes() int64 { return reviewbudget.EffectiveReviewBytesCap() }

type boundedOutput struct {
	bytes.Buffer
	limit int64
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if int64(b.Len())+int64(len(p)) > b.limit {
		return 0, errors.New("git output exceeds review budget")
	}
	return b.Buffer.Write(p)
}
func Git(ctx context.Context, root string, limit int64, args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("git command requires arguments")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
	cmd.WaitDelay = 100 * time.Millisecond
	out := &boundedOutput{limit: limit}
	stderr := &boundedOutput{limit: 4096}
	cmd.Stdout = out
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w (%s)", args[0], err, stderr.String())
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
func Head(ctx context.Context, root string) (string, error) {
	out, err := Git(ctx, root, 256, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	head := strings.TrimSpace(string(out))
	if !validHex(head, 40, 64) {
		return "", errors.New("invalid git HEAD")
	}
	return head, nil
}
func Clean(ctx context.Context, root string) error {
	out, err := Git(ctx, root, 1024*1024, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if len(out) > 0 {
		return errors.New("release review requires a clean committed tree")
	}
	return nil
}
func Blob(ctx context.Context, root, commit, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" || !validHex(commit, 40, 64) || filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, "../") {
		return nil, errors.New("invalid commit blob path")
	}
	entry, err := Git(ctx, root, 4096, "--literal-pathspecs", "ls-tree", "-z", commit, "--", path)
	if err != nil {
		return nil, err
	}
	// Only regular tracked files count; symlink and submodule blobs cannot certify text.
	if !bytes.HasPrefix(entry, []byte("100644 blob ")) && !bytes.HasPrefix(entry, []byte("100755 blob ")) {
		return nil, errors.New("review file is not a regular tracked commit blob")
	}
	return Git(ctx, root, MaxBytes(), "cat-file", "blob", commit+":"+path)
}
