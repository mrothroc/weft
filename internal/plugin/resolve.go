package plugin

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ResolveBinary resolves a binary name to an absolute path.
// Resolution order:
// 1. Absolute path — for names starting with "/"
// 2. Explicit relative — for names starting with "./" or "../"
// 3. Plugin directory — check manifestDir for the binary
// 4. PATH lookup — exec.LookPath for plain names
func ResolveBinary(binary string, manifestDir string) (string, error) {
	if binary == "" {
		return "", fmt.Errorf("binary name is empty")
	}

	// Absolute path: use as-is.
	if filepath.IsAbs(binary) {
		if _, err := os.Stat(binary); err != nil {
			return "", fmt.Errorf("binary %q not found: %w", binary, err)
		}
		return binary, nil
	}

	// Explicit relative to manifest directory.
	if strings.HasPrefix(binary, "./") || strings.HasPrefix(binary, "../") {
		abs := filepath.Join(manifestDir, binary)
		if _, err := os.Stat(abs); err != nil {
			return "", fmt.Errorf("binary %q not found relative to %s: %w", binary, manifestDir, err)
		}
		return abs, nil
	}

	// Plain name: check the plugin directory first (co-located binary),
	// then fall back to PATH lookup.
	if manifestDir != "" {
		candidate := filepath.Join(manifestDir, binary)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}

	// PATH lookup.
	path, err := exec.LookPath(binary)
	if err != nil {
		return "", fmt.Errorf("binary %q not found in plugin directory or PATH: %w", binary, err)
	}
	return path, nil
}
