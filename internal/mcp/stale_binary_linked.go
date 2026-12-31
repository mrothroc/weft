package mcp

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"wefthq.dev/weft/internal/freshness"
)

// linkedSource locates surviving refs after removal. It never supplies a build revision.
type linkedSource struct {
	root, private, common string
	identity              string
	refs                  []string
}

func parseLinkedSource(raw string) *linkedSource {
	fields := strings.Split(raw, ".")
	if len(fields) != 8 || fields[0] != "v1" {
		return nil
	}
	for _, i := range []int{1, 2, 3, 6, 7} {
		if i >= 6 && fields[i] == "-" {
			fields[i] = ""
			continue
		}
		data, err := hex.DecodeString(fields[i])
		if err != nil || len(data) == 0 || strings.ContainsAny(string(data), "\x00\r\n") {
			return nil
		}
		fields[i] = string(data)
		if i <= 3 && (!filepath.IsAbs(fields[i]) || filepath.Clean(fields[i]) != fields[i]) {
			return nil
		}
	}
	for _, n := range fields[4:6] {
		v, err := strconv.ParseUint(n, 10, 64)
		if err != nil || strconv.FormatUint(v, 10) != n {
			return nil
		}
	}
	l := &linkedSource{root: fields[1], private: fields[2], common: fields[3], identity: fields[4] + "." + fields[5]}
	if filepath.Dir(l.private) != filepath.Join(l.common, "worktrees") {
		return nil
	}
	for _, ref := range []string{fields[7], fields[6]} {
		if ref == "" || (len(l.refs) > 0 && ref == l.refs[0]) {
			continue
		}
		if !validLocalBranch(ref) {
			return nil
		}
		l.refs = append(l.refs, ref)
	}
	return l
}

func validLocalBranch(ref string) bool {
	if !strings.HasPrefix(ref, "refs/heads/") || strings.ContainsAny(ref, "~^:?*[\\") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") {
		return false
	}
	for _, c := range ref {
		if c <= 32 || c == 127 {
			return false
		}
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// A moved worktree still has a private registration. A dangling link or
// permission failure is not evidence of a completed removal either.
func (l *linkedSource) removed(root string) freshness.Reason {
	for _, path := range []string{root, l.root, l.private} {
		_, err := os.Lstat(path)
		if err == nil {
			return freshness.ReasonSourceRepositoryInvalid
		}
		if !errors.Is(err, os.ErrNotExist) {
			return freshness.ReasonSourceProbeFailed
		}
	}
	info, err := os.Lstat(l.common)
	if errors.Is(err, os.ErrNotExist) {
		return freshness.ReasonSourceMissing
	}
	if err != nil {
		return freshness.ReasonSourceProbeFailed
	}
	physical, err := filepath.EvalSymlinks(l.common)
	if err != nil {
		return freshness.ReasonSourceProbeFailed
	}
	native, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || physical != l.common || !ok || fmt.Sprintf("%d.%d", native.Dev, native.Ino) != l.identity {
		return freshness.ReasonSourceRepositoryInvalid
	}
	return ""
}

// Observe all tips before returning a comparison operand. A missing branch
// cannot be silently discarded even when the primary HEAD matches.
func (l *linkedSource) observe(ctx context.Context, root, build string) (string, string, freshness.Reason) {
	if reason := l.removed(root); reason != "" {
		return "", "", reason
	}
	dir := "--git-dir=" + l.common
	out, err := sourceGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "HEAD^{commit}")
	if errors.Is(err, errSourceRepository) {
		return "", "", freshness.ReasonSourceRepositoryInvalid
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if err != nil || len(lines) != 3 || !validGitRevision(lines[2]) {
		return "", "", freshness.ReasonSourceProbeFailed
	}
	if lines[0] != l.common || lines[1] != l.common {
		return "", "", freshness.ReasonSourceRepositoryInvalid
	}
	revision, name := lines[2], "HEAD"
	if len(l.refs) > 0 {
		out, err = sourceGit(ctx, append([]string{dir, "show-ref", "--verify"}, l.refs...)...)
		lines = strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if err != nil || len(lines) != len(l.refs) {
			return "", "", freshness.ReasonSourceProbeFailed
		}
		for i, line := range lines {
			tip, ref, ok := strings.Cut(line, " ")
			if !ok || ref != l.refs[i] || !validGitRevision(tip) {
				return "", "", freshness.ReasonSourceProbeFailed
			}
			if revision == build && tip != build {
				revision, name = tip, ref
			}
		}
	}
	if reason := l.removed(root); reason != "" {
		return "", "", reason
	}
	return revision, name, ""
}
