//go:build linux || darwin

package executor

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestArtifactCollectorUnsafeTopology(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, kind := range []string{"fifo", "hardlink", "parent-replaced", "parent-symlink", "unicode-empty", "invalid-utf8"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			out := []process.OutputArtifact{{Name: "opaque", Path: ".weft/artifacts/report"}}
			c, err := PrepareArtifactFiles(root, out)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			leaf := filepath.Join(root, out[0].Path)
			switch kind {
			case "fifo":
				err = unix.Mkfifo(leaf, 0600)
			case "hardlink":
				target := filepath.Join(t.TempDir(), "foreign")
				if err = os.WriteFile(target, []byte("foreign"), 0600); err == nil {
					err = os.Link(target, leaf)
				}
			case "parent-replaced":
				parent := filepath.Dir(leaf)
				if err = os.Rename(parent, parent+"-old"); err == nil {
					err = os.Mkdir(parent, 0700)
				}
			case "parent-symlink":
				parent := filepath.Dir(leaf)
				if err = os.Rename(parent, parent+"-old"); err == nil {
					err = os.Symlink(parent+"-old", parent)
				}
			case "unicode-empty":
				err = os.WriteFile(leaf, []byte("\u2003\u00a0\n"), 0600)
			case "invalid-utf8":
				err = os.WriteFile(leaf, []byte{255}, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.Collect(); err == nil {
				t.Fatalf("accepted unsafe artifact: %s", kind)
			}
		})
	}
}
func TestArtifactCollectorAggregateBoundary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, n := range []int{3, 4} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			root := t.TempDir()
			var outputs []process.OutputArtifact
			for i := 0; i < n; i++ {
				name := "artifact-" + strconv.Itoa(i)
				outputs = append(outputs, process.OutputArtifact{Name: name, Path: ".weft/artifacts/" + name})
			}
			c, err := PrepareArtifactFiles(root, outputs)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			for _, out := range outputs {
				if err := os.WriteFile(filepath.Join(root, out.Path), []byte(strings.Repeat("x", MaxArtifactBytes)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			files, err := c.Collect()
			if n == 3 {
				if err != nil || len(files) != 3 {
					t.Fatalf("exact limit refused: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "ARTIFACT_TOO_LARGE") {
				t.Fatalf("aggregate overflow accepted: %v", err)
			}
		})
	}
}
