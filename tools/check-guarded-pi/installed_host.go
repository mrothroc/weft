//go:build unix

package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"wefthq.dev/weft/core/execproc"
)

// resolveHost never builds or copies a host. Resolve symlinks before the
// repository containment check, so a PATH alias cannot admit a worktree binary.
func resolveHost(repo, override string) (string, error) {
	candidate := override
	if candidate != "" && !filepath.IsAbs(candidate) {
		return "", errors.New("installed weft host override must be absolute")
	}
	if candidate == "" {
		var err error
		candidate, err = exec.LookPath("weft")
		if err != nil {
			return "", errors.New("installed weft host absent")
		}
	}
	path, err := filepath.Abs(candidate)
	if err != nil {
		return "", errors.New("installed weft host unavailable")
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil || !exists(path, true) {
		return "", errors.New("installed weft host unavailable")
	}
	root, err := filepath.Abs(repo)
	if err != nil {
		return "", errors.New("tested repository unavailable")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", errors.New("tested repository unavailable")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", errors.New("installed weft host resolves inside tested repository")
	}
	return path, nil
}

func recordInstalledHost(ctx context.Context, host, project, home, pool string, record *baseline) error {
	before, err := hashFile(host)
	if err != nil {
		return errors.New("installed host fingerprint unavailable")
	}
	r := runProcess(ctx, host, []string{"--version"}, project, childEnvironment(home, pool), 5*time.Second)
	version := strings.TrimSpace(r.Stdout)
	if r.Class != execproc.Success || r.StdoutTruncated || version == "" || len(version) > 4096 || strings.ContainsFunc(version, unicode.IsControl) {
		return errors.New("installed host version unavailable")
	}
	after, err := hashFile(host)
	if err != nil || after != before {
		return errors.New("installed host changed during version observation")
	}
	record.HostPath = host
	record.HostVersion = version
	record.HostSHA256 = before
	return nil
}
