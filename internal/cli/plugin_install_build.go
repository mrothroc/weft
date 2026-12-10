package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// detectGoSourceLayout reports whether sourcePath looks like a Go plugin source
// repository whose binary the installer can build from source. The contract is:
//
//   - sourcePath/go.mod exists (so this is a Go module)
//   - sourcePath/cmd/<pluginName>/main.go exists (the binary entry point
//     conventionally lives there)
//
// Returns the absolute path to the cmd directory and true when both checks
// pass; returns ("", false) otherwise. detectGoSourceLayout never errors —
// callers treat a false result as "not a Go plugin, behave as today (copy
// manifest only)".
func detectGoSourceLayout(sourcePath, pluginName string) (cmdDir string, ok bool) {
	if pluginName == "" {
		return "", false
	}
	if info, err := os.Stat(filepath.Join(sourcePath, "go.mod")); err != nil || info.IsDir() {
		return "", false
	}
	cmdDir = filepath.Join(sourcePath, "cmd", pluginName)
	mainGo := filepath.Join(cmdDir, "main.go")
	if info, err := os.Stat(mainGo); err != nil || info.IsDir() {
		return "", false
	}
	return cmdDir, true
}

// buildGoPluginBinary runs `go build -o <sourcePath>/dist/<pluginName> ./cmd/<pluginName>`
// against sourcePath. Returns the absolute path to the built binary on success.
// The caller is responsible for copying it into the install target's bin/ dir.
//
// Build output goes to dist/<pluginName> relative to sourcePath. This matches
// the convention used by the Go plugin Makefile and is hidden from the
// installed plugin via the tmpDir staging copy.
func buildGoPluginBinary(sourcePath, pluginName string) (string, error) {
	if pluginName == "" {
		return "", fmt.Errorf("plugin name required for build")
	}

	cmdDir, ok := detectGoSourceLayout(sourcePath, pluginName)
	if !ok {
		// More specific error so the operator knows what's missing.
		if _, err := os.Stat(filepath.Join(sourcePath, "go.mod")); err == nil {
			expected := filepath.Join("cmd", pluginName, "main.go")
			return "", fmt.Errorf("source has go.mod but expected %s for plugin %q (rename the cmd directory or use --no-build)", expected, pluginName)
		}
		return "", fmt.Errorf("source %s is not a Go module (no go.mod found)", sourcePath)
	}
	_ = cmdDir

	distDir := filepath.Join(sourcePath, "dist")
	if err := os.MkdirAll(distDir, 0755); err != nil {
		return "", fmt.Errorf("creating dist directory: %w", err)
	}
	binPath := filepath.Join(distDir, pluginName)

	// `go build -o dist/<name> ./cmd/<name>` from sourcePath.
	target := "./cmd/" + pluginName
	build := exec.Command("go", "build", "-o", binPath, target)
	build.Dir = sourcePath
	build.Stdout = os.Stderr // surface compiler output without polluting stdout JSON.
	build.Stderr = os.Stderr
	build.Env = os.Environ()

	if err := build.Run(); err != nil {
		return "", fmt.Errorf("go build failed for plugin %q: %w", pluginName, err)
	}

	if info, err := os.Stat(binPath); err != nil {
		return "", fmt.Errorf("build did not produce expected binary %s: %w", binPath, err)
	} else if info.IsDir() {
		return "", fmt.Errorf("build produced a directory at %s, expected a file", binPath)
	}
	return binPath, nil
}

// installBuiltBinary copies the freshly-built binary into the install staging
// directory at bin/<pluginName>. The staging directory is the temp dir
// installFromLocal uses before the atomic rename into pluginsDir/<name>. We
// install with mode 0755 so the binary is executable for the operator.
func installBuiltBinary(builtBinaryPath, stagingDir, pluginName string) error {
	if pluginName == "" {
		return fmt.Errorf("plugin name required for binary install")
	}
	dest := filepath.Join(stagingDir, "bin", pluginName)
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return fmt.Errorf("creating bin directory in staging: %w", err)
	}
	data, err := os.ReadFile(builtBinaryPath)
	if err != nil {
		return fmt.Errorf("reading built binary: %w", err)
	}
	if err := os.WriteFile(dest, data, 0755); err != nil {
		return fmt.Errorf("writing built binary to staging: %w", err)
	}
	return nil
}
