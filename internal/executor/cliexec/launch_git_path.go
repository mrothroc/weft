package cliexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Walk the searched prefix, including skipped candidates: a process-relative
// earlier entry can select a different Git after the engine changes cwd.
type launchPathWalker struct {
	check             func() error
	classify          func(string) error
	components, bytes int
	pid               string
}

func processRelativePath(path, pid string) bool {
	parts := strings.Split(path, string(filepath.Separator))
	prefix := "/"
	for _, part := range parts {
		prefix = filepath.Join(prefix, part)
		if prefix == "/dev/fd" || prefix == "/dev/stdin" || prefix == "/dev/stdout" || prefix == "/dev/stderr" {
			return true
		}
		if filepath.Dir(prefix) == "/proc" {
			switch filepath.Base(prefix) {
			case "self", "thread-self", "curproc", "curthread", pid:
				return true
			}
		}
	}
	return false
}

func (w *launchPathWalker) walk(path string) error {
	hops := 0
	pending := strings.Split(path, string(filepath.Separator))
	prefix := "/"
	for len(pending) > 0 {
		if err := w.check(); err != nil {
			return err
		}
		expanded := prefix + "/" + strings.Join(pending, "/")
		w.bytes += len(expanded)
		w.components++
		if w.components > 4096 || w.bytes > 256*1024 || len(expanded) > 32*1024 || processRelativePath(expanded, w.pid) {
			if err := w.check(); err != nil {
				return err
			}
			return unavailableGit("unsupported_path_binding", nil)
		}
		part := pending[0]
		pending = pending[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			prefix = filepath.Dir(prefix)
			continue
		}
		next := filepath.Join(prefix, part)
		classificationErr := w.classify(next)
		if checked := w.check(); checked != nil {
			return checked
		}
		if classificationErr != nil {
			return unavailableGit("unsupported_path_binding", nil)
		}
		info, err := os.Lstat(next)
		if checked := w.check(); checked != nil {
			return checked
		}
		if err != nil {
			if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
				return nil
			}
			return unavailableGit("unsupported_path_binding", nil)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > 40 {
				return unavailableGit("unsupported_path_binding", nil)
			}
			target, err := os.Readlink(next)
			if checked := w.check(); checked != nil {
				return checked
			}
			if err != nil || target == "" {
				return unavailableGit("unsupported_path_binding", nil)
			}
			// Do not clean the target: a forbidden intermediate hop still matters.
			if filepath.IsAbs(target) {
				prefix = "/"
			}
			repeated, err := os.Lstat(next)
			if checked := w.check(); checked != nil {
				return checked
			}
			if err != nil || !os.SameFile(info, repeated) || info.ModTime() != repeated.ModTime() || info.Mode() != repeated.Mode() {
				return unavailableGit("unsupported_path_binding", nil)
			}
			pending = append(strings.Split(target, "/"), pending...)
		} else {
			if len(pending) > 0 && !info.IsDir() {
				return nil
			}
			prefix = next
		}
	}
	return w.check()
}

func resolveLaunchGit(env []string, check func() error) (string, error) {
	if err := check(); err != nil {
		return "", err
	}
	path := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			path = strings.TrimPrefix(entry, "PATH=")
		}
	}
	if path == "" || path != os.Getenv("PATH") {
		if err := check(); err != nil {
			return "", err
		}
		return "", unavailableGit("unsupported_path_binding", nil)
	}
	entries := filepath.SplitList(path)
	for _, entry := range entries {
		if !filepath.IsAbs(entry) || filepath.Clean(entry) != entry {
			if err := check(); err != nil {
				return "", err
			}
			return "", unavailableGit("unsupported_path_binding", nil)
		}
	}
	if err := check(); err != nil {
		return "", err
	}
	git, err := exec.LookPath("git")
	if checked := check(); checked != nil {
		return "", checked
	}
	if err != nil || !filepath.IsAbs(git) || path != os.Getenv("PATH") {
		return "", unavailableGit("lookup_failed", nil)
	}
	supplier := -1
	for i, entry := range entries {
		if filepath.Join(entry, "git") == git {
			supplier = i
			break
		}
	}
	if supplier < 0 {
		if err := check(); err != nil {
			return "", err
		}
		return "", unavailableGit("unsupported_path_binding", nil)
	}
	walker := launchPathWalker{check: check, classify: classifyLaunchNamespace, pid: strconv.Itoa(os.Getpid())}
	for _, entry := range entries[:supplier+1] {
		for _, candidate := range []string{entry, filepath.Join(entry, "git")} {
			if err := walker.walk(candidate); err != nil {
				return "", err
			}
		}
	}
	return git, check()
}

func classifyLaunchFilesystem(kind int64, name, component, pid string) error {
	if name == "fdesc" || name == "fdescfs" {
		return unavailableGit("unsupported_path_binding", nil)
	}
	if kind == 0x9fa0 || name == "procfs" || name == "proc" {
		switch component {
		case "self", "thread-self", "curproc", "curthread", pid:
			return unavailableGit("unsupported_path_binding", nil)
		}
	}
	return nil
}
