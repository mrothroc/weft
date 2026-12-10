package gitfixture

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGitFixtureInit(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, separate := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "separate"}[separate], func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, "source")
			options := InitOptions{Files: map[string]string{"line.txt": "before\n"}, Config: [][2]string{{"core.logAllRefUpdates", "false"}}}
			if separate {
				options.SeparateGitDir = filepath.Join(root, "git space é")
			}
			Init(t, repo, options)
			if got := Run(t, repo, "show", "HEAD:line.txt"); got != "before" {
				t.Fatal(got)
			}
			if got := Run(t, repo, "config", "core.logAllRefUpdates"); got != "false" {
				t.Fatal(got)
			}
			if got := Run(t, repo, "branch", "--show-current"); got != "main" {
				t.Fatal(got)
			}
			if separate {
				expected, err := filepath.EvalSymlinks(options.SeparateGitDir)
				if err != nil {
					t.Fatal(err)
				}
				if got := Run(t, repo, "rev-parse", "--absolute-git-dir"); got != expected {
					t.Fatal(got, expected)
				}
			}
		})
	}
}
