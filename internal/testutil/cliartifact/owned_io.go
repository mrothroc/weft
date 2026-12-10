package cliartifact

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// readSelectedInput binds an explicitly selected build input to its resolved
// parent directory. Root.ReadFile refuses any subsequent symlink escape.
func readSelectedInput(path string) ([]byte, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(filepath.Base(resolved))
}

// goExecutable is resolved and hashed at the command composition root. It is
// never populated from an unchecked environment string at an exec call site.
type goExecutable struct {
	path, digest, goroot string
}

func selectGo(candidate string) (goExecutable, error) {
	return selectGoExpected(candidate, "")
}
func selectGoExpected(candidate, expected string) (goExecutable, error) {
	absolute, err := filepath.Abs(candidate)
	if err != nil {
		return goExecutable{}, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return goExecutable{}, err
	}

	if filepath.Base(resolved) != executableName("go") {
		return goExecutable{}, unsupported("selected compiler is not a Go executable")
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return goExecutable{}, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(executableName("go"))
	if err != nil {
		return goExecutable{}, err
	}
	if !info.Mode().IsRegular() {
		return goExecutable{}, unsupported("Go executable is not regular")
	}
	digest, err := selectedGoDigest(resolved, expected)
	if errors.Is(err, errDigestMismatch) {
		return goExecutable{path: resolved, digest: digest}, err
	}
	if err != nil {
		return goExecutable{}, err
	}
	return goExecutable{path: resolved, digest: digest}, nil
}

func (g goExecutable) validate() error {
	if g.path == "" || g.digest == "" {
		return unsupported("missing selected compiler identity")
	}
	actual, err := verifyFileDigest(g.path, g.digest)
	if err != nil && actual == "" {
		return err
	}
	if actual != g.digest {
		return unsupported("selected compiler changed")
	}
	return nil
}

// fixedGo uses the effective GOROOT from the owner-captured build context (or
// its selected-toolchain env probe), never the tool wrapper's build location.
func fixedGo(candidate, goroot, digest string) (goExecutable, error) {
	if !filepath.IsAbs(goroot) {
		return goExecutable{}, unsupported("missing absolute captured GOROOT")
	}
	selected, err := selectGoExpected(candidate, digest)
	if err != nil && !errors.Is(err, errDigestMismatch) {
		return goExecutable{}, err
	}
	root, err := os.OpenRoot(goroot)
	if err != nil {
		return goExecutable{}, err
	}
	defer func() { _ = root.Close() }()
	want, err := root.Stat(filepath.Join("bin", executableName("go")))
	if err != nil {
		return goExecutable{}, err
	}
	actualRoot, err := os.OpenRoot(filepath.Dir(selected.path))
	if err != nil {
		return goExecutable{}, err
	}
	defer func() { _ = actualRoot.Close() }()
	actual, err := actualRoot.Stat(executableName("go"))
	if err != nil {
		return goExecutable{}, err
	}
	if !os.SameFile(want, actual) || selected.digest != digest {
		return goExecutable{}, unsupported("Go executable differs from captured toolchain")
	}
	selected.goroot = goroot
	return selected, nil
}

// Receipts are siblings of the compiler's private build-* directory, never
// arbitrary destinations selected by an inherited environment variable.
func writeCompileReceipt(path, output string, raw []byte) error {
	rootPath := filepath.Dir(filepath.Dir(output))
	name := filepath.Base(path)
	if filepath.Clean(path) != filepath.Join(rootPath, name) || !strings.HasPrefix(filepath.Base(rootPath), "cli-artifacts-") || !strings.HasPrefix(filepath.Base(filepath.Dir(output)), "build-") {
		return unsupported("receipt outside compiler artifact root")
	}
	digest := strings.TrimSuffix(strings.TrimPrefix(name, "driver-recipe-"), ".json")
	if len(digest) != 64 || name != "driver-recipe-"+digest+".json" || strings.Trim(digest, "0123456789abcdef") != "" {
		return unsupported("invalid compiler receipt name")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil {
		return err
	}
	// Windows directory permissions are ACL based; Unix mode bits cannot
	// attest that policy. Both platforms still use the owned Root handle.
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) {
		return unsupported("compiler artifact root is not private")
	}
	return root.WriteFile(name, raw, 0600)
}
