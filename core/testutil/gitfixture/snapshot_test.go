package gitfixture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitFixtureManagedSnapshot(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, separate := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "separate"}[separate], func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "source")
			options := InitOptions{}
			if separate {
				options.SeparateGitDir = filepath.Join(root, "git space é")
			}
			Init(t, source, options)
			tree := filepath.Join(root, "managed", "fixture", "tree")
			Run(t, source, "worktree", "add", "-b", "weft/lease/fixture", tree)
			data := Run(t, tree, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--show-toplevel", "--symbolic-full-name", "HEAD") + "\n"
			capture := filepath.Join(root, "snapshot")
			if err := os.WriteFile(capture, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			snapshot := ReadManagedSnapshot(t, source, capture)
			physical, err := filepath.EvalSymlinks(tree)
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.Workspace != physical || len(snapshot.LeaseWriteDirectories()) != 4 {
				t.Fatal(snapshot)
			}
			for _, invalid := range []string{"missing", strings.Replace(data, "refs/heads/weft/lease/fixture", "refs/heads/other", 1), strings.Replace(data, "refs/heads/weft/lease/fixture", "refs/heads/weft/lease/foreign", 1)} {
				if _, err := parseManagedSnapshot(source, snapshot.CommonDir, invalid); err == nil {
					t.Fatal("malformed fixture snapshot admitted", invalid)
				}
			}
		})
	}
}
