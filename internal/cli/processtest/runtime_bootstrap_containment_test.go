package processtest

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestRuntimeContainmentBeforeBootstrapWritesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", "")
	source := committedRuntimeSource(t)
	if err := os.Mkdir(filepath.Join(source, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"checkout", "linked-common", "aliased-prefix"} {
		t.Run(name, func(t *testing.T) {
			cwd, pool := source, filepath.Join(source, "missing", "pool")
			if name == "linked-common" {
				cwd = filepath.Join(t.TempDir(), "linked")
				cliWorkspaceGit(t, source, "worktree", "add", "--detach", cwd, "HEAD")
				t.Cleanup(func() { cliWorkspaceGit(t, source, "worktree", "remove", "--force", cwd) })
				pool = filepath.Join(source, ".git", "missing", "pool")
			}
			if name == "aliased-prefix" {
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(source, alias); err != nil {
					t.Fatal(err)
				}
				pool = filepath.Join(alias, "missing", "pool")
			}
			before := bootstrapCheckoutManifest(t, source)
			cmd := exec.Command(cliartifact.RequiredCLIExecutable(t), "-test.run=^TestRuntimeContainmentBeforeBootstrapChild$") // #nosec G204 G702 -- re-exec of the current test binary with fixed arguments.
			cmd.Dir = cwd
			cmd.Env = append(os.Environ(), "WEFT_TEST_RUNTIME_BOOTSTRAP_CHILD=1", "WEFT_RUNTIME_DIR="+pool, "WEFT_BUNDLED_PLUGIN_CACHE=")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "must be outside source checkout") {
				t.Fatalf("early refusal missing: %v %s", err, out)
			}
			if _, err := os.Lstat(pool); !os.IsNotExist(err) {
				t.Fatalf("bootstrap wrote runtime root before refusal: %v", err)
			}
			if after := bootstrapCheckoutManifest(t, source); !reflect.DeepEqual(before, after) {
				t.Fatalf("checkout changed: before=%v after=%v", before, after)
			}
		})
	}
}

// Include Git metadata as well as the working tree: git status would miss a
// cache or other write beneath the common directory, or a same-byte rewrite.
func bootstrapCheckoutManifest(t *testing.T, root string) map[string]string {
	t.Helper()
	manifest := map[string]string{}
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		value := fmt.Sprintf("%s %d", info.Mode(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path) // #nosec G122 -- path is walked within this test-owned checkout; no concurrent adversarial writer is involved.
			if err != nil {
				return err
			}
			value += fmt.Sprintf(" %x", sha256.Sum256(data))
		} else if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			value += " " + target
		}
		manifest[rel] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}
