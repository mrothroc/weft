package scriptrun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RootEnv names the env var that designates the only directory tree from which
// the script_runner gate may execute scripts. It is fail-closed: if unset, the
// script gate refuses to run anything.
const RootEnv = "WEFT_GATE_SCRIPT_ROOT"

// ValidatePath confines script execution to the configured gate-script root and
// refuses a tree a non-owner could swap. Because gates.evaluate is reachable by
// an agent over the stdio protocol, an unconfined or attacker-swappable
// script_path would be an arbitrary-code-execution surface. The caller's path
// is confined lexically, then every component from the root down to the script
// is walked without following links: each must be a non-symlink owned by the
// effective uid or root and not group- or world-writable. The configured root
// may itself be a symlink (resolved once from trusted configuration). The gate
// is disabled when no root is configured.
func ValidatePath(scriptPath string) (string, error) {
	return ValidatePathAfterContainment(scriptPath, nil)
}

// ValidatePathAfterContainment exists for deterministic race tests: it injects
// a callback that runs after lexical containment but before the trust walk, so
// a test can swap a path component at exactly that boundary. Production passes
// nil; the callback must not be used anywhere else.
func ValidatePathAfterContainment(scriptPath string, afterContainment func()) (string, error) {
	if strings.TrimSpace(scriptPath) == "" {
		return "", fmt.Errorf("script_path is required")
	}
	root := strings.TrimSpace(os.Getenv(RootEnv))
	if root == "" {
		return "", fmt.Errorf("script gate execution is disabled: %s is not configured", RootEnv)
	}
	rootResolved, err := ResolveDir(root)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", RootEnv, err)
	}
	rel, err := scriptPathRel(rootResolved, root, scriptPath)
	if err != nil {
		return "", err
	}
	if afterContainment != nil {
		afterContainment()
	}
	if err := verifyScriptTrust(rootResolved, rel); err != nil {
		return "", err
	}
	return filepath.Join(rootResolved, rel), nil
}

// scriptPathRel confines the caller's path to the root lexically, before any
// filesystem access. A relative path is used as given; an absolute path must
// lie under the resolved root or under the configured root as written. The
// returned path is relative to the resolved root.
func scriptPathRel(rootResolved, root, scriptPath string) (string, error) {
	clean := filepath.Clean(scriptPath)
	if !filepath.IsAbs(clean) {
		if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("script_path %q escapes the gate script root", scriptPath)
		}
		return clean, nil
	}
	if rel, ok := lexicalRel(rootResolved, clean); ok {
		return rel, nil
	}
	if rootAbs, err := filepath.Abs(root); err == nil {
		if rel, ok := lexicalRel(filepath.Clean(rootAbs), clean); ok {
			return rel, nil
		}
	}
	return "", fmt.Errorf("script_path %q escapes the gate script root", scriptPath)
}

// verifyScriptTrust opens the resolved root and walks every component down to
// the script with no-follow metadata lookups. One walk covers containment and
// trust; it never follows a link, so a swapped component is refused rather than
// resolved.
func verifyScriptTrust(rootResolved, rel string) error {
	root, err := os.OpenRoot(rootResolved)
	if err != nil {
		return fmt.Errorf("stat script_path: %w", err)
	}
	defer func() { _ = root.Close() }()

	rootInfo, err := root.Lstat(".")
	if err != nil {
		return fmt.Errorf("stat script_path: %w", err)
	}
	if err := ScriptComponentTrust(rootInfo, ".", true, false); err != nil {
		return err
	}

	comps := strings.Split(rel, string(os.PathSeparator))
	prefix := ""
	for i, comp := range comps {
		prefix = filepath.Join(prefix, comp)
		info, err := root.Lstat(prefix)
		if err != nil {
			return fmt.Errorf("stat script_path: %w", err)
		}
		if err := ScriptComponentTrust(info, prefix, false, i == len(comps)-1); err != nil {
			return err
		}
	}
	return nil
}

// ResolveDir returns the absolute, symlink-resolved form of a directory path.
func ResolveDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// lexicalRel returns candidate's path relative to root when it is root itself
// or nested under it. Both paths must already be absolute and cleaned.
func lexicalRel(root, candidate string) (string, bool) {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return rel, true
}
