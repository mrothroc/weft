package mcp

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/storepaths"
)

// strandIDFileName is the project-local strand ID file name.
const strandIDFileName = "strand_id"

// ReadOrCreateStrandID reads the strand ID from {projectRoot}/.weft/strand_id.
// If the file does not exist (or is blank), it generates a new strand ID
// (s-{random hex}) and writes it to disk.
//
// A strand ID is a neutral, machine-local session/correlation identifier. It
// carries no domain semantics: the host uses it to correlate fire-and-forget
// activity-mirroring events emitted from a single working checkout. The helper
// lives in the domain-neutral host MCP layer so any component-mirroring caller
// can reuse it without importing a plugin.
func ReadOrCreateStrandID(projectRoot string) (string, error) {
	dir := filepath.Join(projectRoot, storepaths.DirName)
	path := filepath.Join(dir, strandIDFileName)

	switch data, err := os.ReadFile(path); {
	case err == nil:
		if id := string(bytes.TrimSpace(data)); id != "" {
			return id, nil
		}
		// Blank/whitespace-only file: fall through and regenerate.
	case os.IsNotExist(err):
		// No strand id yet: fall through and create one.
	default:
		// A real read error (e.g. permission denied) must not be masked by
		// silently overwriting the file with a fresh id.
		return "", fmt.Errorf("read strand id: %w", err)
	}

	// Generate a new strand ID.
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate strand id: %w", err)
	}
	id := fmt.Sprintf("s-%x", b)

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create %s dir: %w", storepaths.DirName, err)
	}
	if err := os.WriteFile(path, []byte(id+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("write strand id: %w", err)
	}

	return id, nil
}
