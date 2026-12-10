//go:build linux || darwin

package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/process"
)

// These tests pin the typed reasons of ADR 0023's collection clauses. The
// sibling topology test proves each input is refused; it accepts any error,
// so a refusal that reported the wrong reason would pass it.

func adr0023Collector(t *testing.T) (*ArtifactFiles, string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	out := []process.OutputArtifact{{Name: "opaque", Path: ".weft/artifacts/report.md"}}
	c, err := PrepareArtifactFiles(root, out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, root, filepath.Join(root, out[0].Path)
}

func adr0023WantReason(t *testing.T, files []ArtifactFile, err error, want string) {
	t.Helper()
	var failure *ArtifactError
	if !errors.As(err, &failure) || failure.Reason != want || failure.ReasonCode() != want {
		t.Fatalf("want typed %s, got %T %v", want, err, err)
	}
	if files != nil {
		t.Fatalf("a refused collection returned files: %+v", files)
	}
}

// TestADR0023DeclaredTextMustBeUTF8 pins ARTIFACT_MALFORMED for content that
// is not valid UTF-8, and keeps it apart from the empty-content reason.
func TestADR0023DeclaredTextMustBeUTF8(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content []byte
		want    string
	}{
		{"lone invalid byte", []byte{0xff}, "ARTIFACT_MALFORMED"},
		{"truncated multibyte sequence", []byte("report \xe2\x82"), "ARTIFACT_MALFORMED"},
		{"invalid byte inside text", []byte("valid text\xc0\xafmore text\n"), "ARTIFACT_MALFORMED"},
		{"invalid byte among whitespace", []byte(" \n\xfe\t"), "ARTIFACT_MALFORMED"},
		{"ASCII whitespace only", []byte(" \n\t\r"), "ARTIFACT_EMPTY"},
		{"Unicode whitespace only", []byte("  　\n"), "ARTIFACT_EMPTY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, leaf := adr0023Collector(t)
			if err := os.WriteFile(leaf, tc.content, 0600); err != nil {
				t.Fatal(err)
			}
			files, err := c.Collect()
			adr0023WantReason(t, files, err, tc.want)
		})
	}
	t.Run("valid multibyte text is collected", func(t *testing.T) {
		c, _, leaf := adr0023Collector(t)
		if err := os.WriteFile(leaf, []byte("résumé ☃\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Collect(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestADR0023ObservedTopologyChangeIsTyped pins ARTIFACT_CHANGED for the two
// changes a test can stage between preparation and collection: the workspace
// root replaced, and the artifact directory replaced. In both fixtures the
// descriptors pinned at preparation still reach a complete, valid file, so a
// collector that stopped comparing identities would return it.
func TestADR0023ObservedTopologyChangeIsTyped(t *testing.T) {
	t.Run("workspace root replaced", func(t *testing.T) {
		c, root, leaf := adr0023Collector(t)
		if err := os.WriteFile(leaf, []byte("written before the swap"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(root, root+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(leaf), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(leaf, []byte("planted in the replacement"), 0600); err != nil {
			t.Fatal(err)
		}
		files, err := c.Collect()
		adr0023WantReason(t, files, err, "ARTIFACT_CHANGED")
	})
	t.Run("artifact directory replaced", func(t *testing.T) {
		c, _, leaf := adr0023Collector(t)
		if err := os.WriteFile(leaf, []byte("written before the swap"), 0600); err != nil {
			t.Fatal(err)
		}
		parent := filepath.Dir(leaf)
		if err := os.Rename(parent, parent+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(parent, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(leaf, []byte("planted in the replacement"), 0600); err != nil {
			t.Fatal(err)
		}
		files, err := c.Collect()
		adr0023WantReason(t, files, err, "ARTIFACT_CHANGED")
	})
	t.Run("unchanged topology is collected", func(t *testing.T) {
		c, _, leaf := adr0023Collector(t)
		if err := os.WriteFile(leaf, []byte("stable"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Collect(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestADR0023CollectionFreezesBytesAndDigest pins the freeze: the snapshot
// carries the exact bytes read and their SHA-256, and a later rewrite of the
// file changes neither.
func TestADR0023CollectionFreezesBytesAndDigest(t *testing.T) {
	c, _, leaf := adr0023Collector(t)
	const content = "frozen bytes\n"
	if err := os.WriteFile(leaf, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := c.Collect()
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v files=%d", err, len(files))
	}
	sum := sha256.Sum256([]byte(content))
	want := hex.EncodeToString(sum[:])
	if err := os.WriteFile(leaf, []byte("rewritten after collection, longer than before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if string(files[0].Content) != content || files[0].Digest != want {
		t.Fatalf("snapshot not frozen: content=%q digest=%s want %s", files[0].Content, files[0].Digest, want)
	}
	if files[0].Name != "opaque" || files[0].Path != ".weft/artifacts/report.md" {
		t.Fatalf("snapshot lost its declaration: %+v", files[0])
	}
}
