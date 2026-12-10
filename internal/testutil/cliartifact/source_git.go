package cliartifact

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// sourceGit is captured by the build-context owner, never from a test's Env.
type sourceGit struct {
	Path, SHA, Home string
	Policy          string
	Environment     []string
}

func captureSourceGit(home string) (sourceGit, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return sourceGit{}, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return sourceGit{}, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return sourceGit{}, err
	}
	digest, err := fileDigest(path)
	if err != nil {
		return sourceGit{}, err
	}
	if err := os.Mkdir(home, 0700); err != nil {
		return sourceGit{}, err
	}
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "HOME=" + home, "LC_ALL=C", "PATH=" + os.Getenv("PATH")}
	for _, key := range []string{"SystemRoot", "WINDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return sourceGit{Path: path, SHA: digest, Home: home, Policy: "hermetic-v1", Environment: env}, nil
}

func (g sourceGit) output(ctx context.Context, root string, args ...string) ([]byte, error) {
	if _, err := verifyFileDigest(g.Path, g.SHA); err != nil {
		return nil, unsupported("source Git executable changed")
	}
	info, err := os.Lstat(g.Home)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) {
		return nil, unsupported("source Git home is not private")
	}
	entries, err := os.ReadDir(g.Home)
	if err != nil {
		return nil, err
	}
	if len(entries) != 0 {
		return nil, unsupported("source Git home is not empty")
	}
	cmd := exec.CommandContext(ctx, g.Path, append([]string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, args...)...)
	cmd.Dir = root
	cmd.Env = append([]string(nil), g.Environment...)
	return cmd.Output()
}

func (g sourceGit) names(ctx context.Context, root string) ([]byte, error) {
	return g.output(ctx, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go", "*.pgo", "go.mod", "go.sum", "go.work", "go.work.sum")
}
