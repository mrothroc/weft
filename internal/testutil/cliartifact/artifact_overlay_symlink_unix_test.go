//go:build unix

package cliartifact

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Go matches overlay paths against package directories it has resolved through
// symlinks. A repository root reached through a symlink must still have its
// overlay applied, or the shared build silently omits the overlaid source.
func TestArtifactOverlayAppliesThroughSymlinkedRoot(t *testing.T) {
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(artifacts.root, alias); err != nil {
		t.Fatal(err)
	}
	saved := artifacts.root
	artifacts.root = alias
	t.Cleanup(func() { artifacts.root = saved })
	marker := "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc init() {\n\tif os.Getenv(\"WEFT_OVERLAY_MARK\") == \"1\" {\n\t\tfmt.Print(\"overlaid\")\n\t\tos.Exit(0)\n\t}\n}\n"
	overlay := map[string][]byte{"internal/cli/testdata/root_scoped_plugin/overlay_marker_symlink.go": []byte(marker)}
	binary, err := buildArtifactEnvironment(t.Context(), "./internal/cli/testdata/root_scoped_plugin", []string{"build"}, overlay, nil, artifacts.env)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Env = append(os.Environ(), "WEFT_OVERLAY_MARK=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "overlaid") {
		t.Fatalf("shared build through a symlinked root omitted its overlay: err=%v output=%q", err, out)
	}
}
