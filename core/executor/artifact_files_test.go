package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestArtifactCollector(t *testing.T) {
	if !ArtifactPlatformSupported {
		t.Skip("collector support is limited to Linux and Darwin")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, tc := range []struct{ name, content, want string }{{"missing", "", "ARTIFACT_MISSING"}, {"empty", " \n\t", "ARTIFACT_EMPTY"}, {"large", strings.Repeat("x", MaxArtifactBytes+1), "ARTIFACT_TOO_LARGE"}, {"good", "frozen", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			out := []process.OutputArtifact{{Name: "opaque", Path: ".weft/artifacts/output.md"}}
			c, err := PrepareArtifactFiles(root, out)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if tc.name != "missing" {
				if err := os.WriteFile(filepath.Join(root, out[0].Path), []byte(tc.content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			files, err := c.Collect()
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %s got %v", tc.want, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, out[0].Path), []byte("changed"), 0600); err != nil {
				t.Fatal(err)
			}
			if string(files[0].Content) != "frozen" {
				t.Fatal("snapshot changed")
			}
		})
	}
}
func TestArtifactFreshSlotsAndNoFollow(t *testing.T) {
	if !ArtifactPlatformSupported {
		t.Skip("collector support is limited to Linux and Darwin")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	out := []process.OutputArtifact{{Name: "opaque", Path: ".weft/artifacts/output.md"}}
	c, err := PrepareArtifactFiles(root, out)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	leaf := filepath.Join(root, out[0].Path)
	if err := os.WriteFile(leaf, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err = PrepareArtifactFiles(root, out)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Collect(); err == nil {
		t.Fatal("reused stale slot")
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, leaf); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Collect(); err == nil {
		t.Fatal("followed leaf symlink")
	}
	if _, err := PrepareArtifactFiles(root, out); err == nil {
		t.Fatal("unlinked unsafe prior leaf")
	}
}
