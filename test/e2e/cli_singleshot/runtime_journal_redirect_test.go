//go:build darwin || linux

package cli_singleshot

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLISingleShotPromptRuntimeJournalRedirect(t *testing.T) {
	for _, name := range []string{"redirected", "default_runtime_positive_control"} {
		t.Run(name, func(t *testing.T) {
			f := newForegroundProof(t)
			promptProofConfig(t, f, f.root, 30*time.Second)
			cache := singleShotPrivateDir(t, "bundle")
			f.env = singleShotEnv(f.env, "WEFT_BUNDLED_PLUGIN_CACHE="+cache)
			homeRuntime, err := runtimepath.Resolve("", f.home)
			if err != nil {
				t.Fatal(err)
			}
			homeJournal := filepath.Join(homeRuntime.Root, "maintenance")
			singleShotWrite(t, filepath.Join(homeJournal, "fixture-sentinel"), "unchanged\n", 0600)
			before := snapshotJournal(t, homeJournal)
			journal := filepath.Join(f.runtime, "maintenance")
			if name == "default_runtime_positive_control" {
				f.env = e2eutil.WithoutEnv(f.env, "WEFT_RUNTIME_DIR")
				journal = homeJournal
			}
			base := singleShotGit(t, f.root, "rev-parse", "HEAD")
			out, stderr, code := f.run(t, promptProofArgs("pi", f.root, proofModel)...)
			if code != 0 {
				t.Fatalf("dispatch exit=%d\n%s\n%s", code, out, stderr)
			}
			assertForegroundResult(t, f, out, base)
			after := snapshotJournal(t, homeJournal)
			if got := maps.Equal(before, after); got != (name == "redirected") {
				t.Fatalf("sentinel home journal unchanged=%t in %s", got, name)
			}
			index, err := os.ReadFile(filepath.Join(journal, "index.json"))
			if err != nil || len(index) == 0 {
				t.Fatalf("dispatch wrote no maintenance journal in %s: %v", journal, err)
			}
			t.Logf("maintenance index written under %s", journal)
		})
	}
}

func snapshotJournal(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := make(map[string]string)
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			tree[path+"/"] = ""
			return nil
		}
		raw, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			return err
		}
		tree[path] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
