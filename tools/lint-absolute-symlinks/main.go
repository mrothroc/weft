// Command lint-absolute-symlinks fails when a tracked symlink in weft points at
// an absolute or otherwise machine-local path: a POSIX absolute path (`/...`), a
// home-relative target (`~/...`), or a Windows absolute/UNC path (`C:\...`,
// `\\server\...`).
//
// Root cause this closes: weft is open-source-bound, but main tracked a hook
// script symlink in `.claude/plugins/weft/hooks/scripts/` whose target was the
// maintainer's home directory. The link was broken on every other checkout, it
// leaked a machine-local path into a repository that is going public (against
// the OSS rule of no machine-local paths in public text), and any tool that
// hashed the tracked tree by content (following links) saw host-dependent
// bytes. A relative symlink resolves in every checkout and is allowed; only a
// machine-local target is refused.
//
// # Scope
//
// Every tracked file is enumerated with `git ls-files -s` (the index, i.e. what
// a commit would record; in a clean checkout this equals HEAD). The index is
// used rather than HEAD so a reintroduction is caught at commit time, and so the
// removal staged by `git rm` reads as already clean. A zero-file enumeration
// means the guard was pointed at the wrong root and refuses with exit 2 rather
// than passing vacuously.
//
// # Selftest
//
// The guard takes an optional positional root (default "."), so the Makefile
// selftest can run it against a throwaway fixture repository containing an
// intentionally absolute symlink and assert exit 1 naming the offender, then
// against a clean fixture and assert exit 0.
//
// Exit codes: 0 = clean, 1 = at least one machine-local symlink target, 2 =
// operational or vacuous failure (git unavailable, unreadable index, empty
// enumeration).
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// symlinkMode is the git file mode for a symbolic link.
const symlinkMode = "120000"

// violation is one tracked symlink whose target is machine-local.
type violation struct {
	path   string
	target string
}

// isMachineLocalAbsolute reports whether a symlink target is machine-local:
// POSIX absolute, home-relative, or Windows absolute/UNC. Relative targets are
// portable and return false.
func isMachineLocalAbsolute(target string) bool {
	if target == "" {
		return false
	}
	if filepath.IsAbs(target) {
		return true
	}
	if target == "~" || strings.HasPrefix(target, "~/") {
		return true
	}
	return isWindowsAbsolute(target)
}

func isWindowsAbsolute(target string) bool {
	if strings.HasPrefix(target, `\\`) {
		return true
	}
	return len(target) >= 3 && isASCIILetter(target[0]) && target[1] == ':' && (target[2] == '\\' || target[2] == '/')
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// scan enumerates the tracked index under root and returns every symlink whose
// target is machine-local, plus the tracked-file and symlink counts (for the
// vacuous-enumeration refusal and the OK message).
func scan(root string) (violations []violation, tracked, symlinks int, err error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-s", "-z").Output() //nolint:gosec // fixed argv, root is the configured repository
	if err != nil {
		return nil, 0, 0, fmt.Errorf("git ls-files: %w", err)
	}
	for _, record := range bytes.Split(out, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		tab := bytes.IndexByte(record, '\t')
		if tab < 0 {
			return nil, 0, 0, fmt.Errorf("malformed git ls-files record: %q", record)
		}
		meta := strings.Fields(string(record[:tab]))
		if len(meta) < 2 {
			return nil, 0, 0, fmt.Errorf("malformed git ls-files metadata: %q", record[:tab])
		}
		tracked++
		if meta[0] != symlinkMode {
			continue
		}
		symlinks++
		target, err := readBlob(root, meta[1])
		if err != nil {
			return nil, 0, 0, err
		}
		if isMachineLocalAbsolute(target) {
			violations = append(violations, violation{path: string(record[tab+1:]), target: target})
		}
	}
	return violations, tracked, symlinks, nil
}

// readBlob returns the target stored in a symlink blob. git stores the exact
// readlink bytes, so only a single trailing newline (which git does not write)
// is trimmed defensively.
func readBlob(root, object string) (string, error) {
	out, err := exec.Command("git", "-C", root, "cat-file", "blob", object).Output() //nolint:gosec // object hash comes from git ls-files
	if err != nil {
		return "", fmt.Errorf("git cat-file blob %s: %w", object, err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// rootFromArgs returns the scan root: the optional first positional argument,
// or the current directory. The Makefile selftest passes a throwaway fixture
// repository here so the guard can be watched failing on a known offender.
func rootFromArgs(args []string) string {
	if len(args) > 0 && args[0] != "" {
		return args[0]
	}
	return "."
}

func main() {
	os.Exit(run(rootFromArgs(os.Args[1:]), os.Stdout, os.Stderr))
}

// run scans root and returns the process exit code.
func run(root string, stdout, stderr io.Writer) int {
	violations, tracked, symlinks, err := scan(root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "lint-absolute-symlinks:", err)
		return 2
	}
	if tracked == 0 {
		_, _ = fmt.Fprintln(stderr, "lint-absolute-symlinks: enumerated ZERO tracked files; the guard is pointed at the wrong root (git ls-files found nothing), so it would be vacuous.")
		return 2
	}
	if len(violations) == 0 {
		_, _ = fmt.Fprintf(stdout, "lint-absolute-symlinks: OK (%d tracked files; %d symlink(s); none machine-local)\n", tracked, symlinks)
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "lint-absolute-symlinks: %d tracked symlink(s) point at a machine-local absolute path:\n", len(violations))
	for _, v := range violations {
		_, _ = fmt.Fprintf(stderr, "  %s -> %s\n", v.path, v.target)
	}
	_, _ = fmt.Fprintln(stderr, "\nA tracked symlink must be relative so it resolves in every checkout; an absolute, home-relative or Windows target leaks a machine-local path and breaks on other machines. Replace it with a relative link or a tracked file.")
	return 1
}
