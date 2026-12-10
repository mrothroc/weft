// Package gitfixture supplies independent Git repositories for tests. It has no
// dependency on executors or their argument builders.
package gitfixture

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func Run(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out)+stderr.String())
	}
	return strings.TrimSpace(string(out))
}

type InitOptions struct {
	SeparateGitDir string
	Config         [][2]string
	Files          map[string]string
	Message        string
}

// Init creates the initial commit only; scenario-specific branches and managed
// provisioning remain with the calling test.
func Init(t *testing.T, root string, options InitOptions) {
	t.Helper()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"init", "-b", "main"}
	if options.SeparateGitDir != "" {
		args = append(args, "--separate-git-dir", options.SeparateGitDir)
	}
	Run(t, root, args...)
	for _, pair := range append([][2]string{{"user.name", "Fixture"}, {"user.email", "fixture@example.invalid"}, {"commit.gpgsign", "false"}}, options.Config...) {
		Run(t, root, "config", pair[0], pair[1])
	}
	for name, data := range options.Files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		Run(t, root, "add", "--", name)
	}
	message := options.Message
	if message == "" {
		message = "initial"
	}
	Run(t, root, "commit", "--allow-empty", "-m", message)
}
