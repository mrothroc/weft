package executor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func localOnlyGitEnv(env []string) []string {
	return append(slices.Clone(env), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
}

func hasPromisorConfig(config string) bool {
	for _, line := range strings.Split(config, "\n") {
		key, _, _ := strings.Cut(line, "=")
		key = strings.ToLower(key)
		if key == "extensions.partialclone" || strings.HasSuffix(key, ".promisor") {
			return true
		}
	}
	return false
}

// writeAskpassScript creates a temporary script that prints GIT_TOKEN.
// Returns the script path, a cleanup function, and any error.
// The script is used via GIT_ASKPASS to keep credentials out of the process list
// and to avoid writing the token to disk.
func writeAskpassScript() (string, func(), error) {
	f, err := os.CreateTemp("", "weft-askpass-*.sh")
	if err != nil {
		return "", nil, err
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$GIT_TOKEN\"\n"
	if _, err := f.WriteString(script); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", nil, err
	}
	_ = f.Close()
	if err := os.Chmod(f.Name(), 0o700); err != nil {
		_ = os.Remove(f.Name())
		return "", nil, err
	}
	return f.Name(), func() { _ = os.Remove(f.Name()) }, nil
}

// redactToken replaces any occurrence of x-access-token credentials in a
// string with a redacted placeholder, preventing token leakage in logs.
func redactToken(s string) string {
	return tokenPattern.ReplaceAllString(s, "x-access-token:***@$1")
}

// tokenPattern matches x-access-token:<token>@<host> in URLs.
// The token match is intentionally greedy so embedded '@' characters are
// consumed up to the final separator before the hostname.
var tokenPattern = regexp.MustCompile(`x-access-token:[^\s]+@([^/\s]+)`)

// --- helpers ---

// safeGitArgPattern matches values safe for use as git arguments:
// alphanumeric, hyphens, underscores, dots, slashes, colons, and @ (for URLs).
// Must not start with a hyphen (flag injection). Allows absolute paths (leading /).
var safeGitArgPattern = regexp.MustCompile(`^[a-zA-Z0-9/][a-zA-Z0-9._/@:+-]*$`)

// validateGitArg rejects values that could be interpreted as git flags
// or contain path traversal sequences.
func validateGitArg(name, value string) error {
	if value == "" {
		return nil
	}
	if !safeGitArgPattern.MatchString(value) {
		return fmt.Errorf("%s contains invalid characters: %q", name, value)
	}
	// Reject path traversal: Clean() normalizes ".." sequences.
	cleaned := filepath.Clean(value)
	if cleaned != value && cleaned+"/" != value {
		return fmt.Errorf("%s contains path traversal: %q", name, value)
	}
	return nil
}

func cloneRepo(ctx context.Context, dir, repoURL, branch string) error {
	if err := validateGitArg("repoURL", repoURL); err != nil {
		return err
	}
	if err := validateGitArg("branch", branch); err != nil {
		return err
	}
	// Clone into a uniquely-named temp dir, then rename to avoid removing
	// the pre-created directory (which could race with other operations).
	cloneDir := dir + "-clone-" + filepath.Base(dir)
	args := []string{"clone"}
	if branch != "" {
		args = append(args, "--branch", branch)
	}
	args = append(args, "--", repoURL, cloneDir)

	cmd := exec.CommandContext(ctx, "git", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(cloneDir)
		return fmt.Errorf("git clone: %w\n%s", err, out)
	}

	// Remove original pre-created empty dir and rename clone in its place.
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		_ = os.RemoveAll(cloneDir)
		return fmt.Errorf("remove pre-created dir: %w", err)
	}
	if err := os.Rename(cloneDir, dir); err != nil {
		// os.Rename fails across mount points (EXDEV). Fall back to a
		// pure-Go recursive copy to avoid depending on the mv binary.
		_ = os.RemoveAll(dir) // ensure target gone
		if err2 := copyDir(cloneDir, dir); err2 != nil {
			_ = os.RemoveAll(cloneDir)
			return fmt.Errorf("rename cloned dir (fallback copy also failed): %w; copy: %v", err, err2)
		}
		_ = os.RemoveAll(cloneDir)
	}
	return nil
}
