package cliartifact

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const goBindingFile = "go-owner.json"
const goRecursionEnv = "GO_WEFT_CLI_GO_RECURSION"

type goOwnerBinding struct {
	Schema                  int
	GoPath, GoSHA, OwnerSHA string
}

// Identity exclusion is shared by initial selection and recovered bindings.
// Comparing bytes also excludes renamed/hard-linked copies of the owner.
func rejectOwnerExecutable(candidate string) error {
	_, _, err := ownerExecutablePaths(candidate)
	return err
}

func ownerExecutablePaths(candidate string) (string, string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		return "", "", err
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", err
	}
	if self == resolved {
		return "", "", unsupported("owner executable cannot be real Go")
	}
	return self, resolved, nil
}

func selectedGoDigest(candidate, expected string) (string, error) {
	self, candidate, err := ownerExecutablePaths(candidate)
	if err != nil {
		return "", err
	}
	ownerSHA, err := fileDigest(self)
	if err != nil {
		return "", err
	}
	candidateSHA, err := verifiedDigests.digest(candidate, expected)
	if err != nil && !errors.Is(err, errDigestMismatch) {
		return "", err
	}
	if candidateSHA == ownerSHA {
		return "", unsupported("owner executable copy cannot be real Go")
	}
	return candidateSHA, err
}

func markerForOwner(value, ownerSHA string) bool {
	return value == ownerSHA || strings.HasPrefix(value, ownerSHA+":")
}

func privateGoDirectory(path string) (*os.Root, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) {
		_ = root.Close()
		return nil, unsupported("Go binding directory is not private")
	}
	return root, nil
}

func readGoOwnerBinding(self, ownerSHA string) (goExecutable, error) {
	goBindings.Lock()
	defer goBindings.Unlock()
	root, err := privateGoDirectory(filepath.Dir(self))
	if err != nil {
		return goExecutable{}, unsupported("missing recoverable Go binding: " + err.Error())
	}
	defer func() { _ = root.Close() }()
	file, err := root.Open(goBindingFile)
	if err != nil {
		return goExecutable{}, unsupported("missing recoverable Go binding: " + err.Error())
	}
	defer func() { _ = file.Close() }()
	binding, recordKey, err := cachedGoBinding(file, self, ownerSHA)
	if err != nil {
		return goExecutable{}, unsupported("missing recoverable Go binding: " + err.Error())
	}
	if binding.Schema != 1 || binding.OwnerSHA != ownerSHA || !filepath.IsAbs(binding.GoPath) || binding.GoSHA == "" {
		return goExecutable{}, unsupported("Go binding identity mismatch")
	}
	selected, err := selectGoExpected(binding.GoPath, binding.GoSHA)
	if errors.Is(err, errDigestMismatch) {
		return goExecutable{}, unsupported("captured real Go digest changed")
	}
	if err != nil {
		return goExecutable{}, err
	}
	if selected.digest != binding.GoSHA {
		return goExecutable{}, unsupported("captured real Go digest changed")
	}
	if filepath.Dir(selected.path) == filepath.Dir(self) {
		return goExecutable{}, unsupported("real Go cannot be inside shim directory")
	}
	rememberGoBinding(file, self, ownerSHA, binding, recordKey)
	return selected, nil
}

// Only the original owner may search PATH. A copied owner named go always
// recovers its sibling record, even when every private environment key was scrubbed.
func captureGoOwnerInputs(environment []string) (goOwnerInputs, error) {
	self, err := os.Executable()
	if err != nil {
		return goOwnerInputs{}, err
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		return goOwnerInputs{}, err
	}
	ownerSHA, err := fileDigest(self)
	if err != nil {
		return goOwnerInputs{}, err
	}
	return goOwnerInputs{self: self, ownerSHA: ownerSHA, marker: environmentValue(environment, goRecursionEnv), realGo: environmentValue(environment, realGoEnv), shim: environmentValue(environment, shimEnv), path: environmentValue(environment, "PATH")}, nil
}

type goOwnerInputs struct{ self, ownerSHA, marker, realGo, shim, path string }

func recoverGoOwner() (goExecutable, string, string, bool, error) {
	inputs, err := captureGoOwnerInputs(os.Environ())
	if err != nil {
		return goExecutable{}, "", "", false, err
	}
	return recoverGoOwnerFrom(inputs)
}

func recoverGoOwnerFrom(inputs goOwnerInputs) (goExecutable, string, string, bool, error) {
	self, ownerSHA := inputs.self, inputs.ownerSHA
	if markerForOwner(inputs.marker, ownerSHA) {
		return goExecutable{}, self, ownerSHA, false, unsupported("Go shim recursion marker already present")
	}
	isShim := filepath.Base(self) == executableName("go")
	if isShim {
		selected, err := readGoOwnerBinding(self, ownerSHA)
		if err == nil {
			err = observeShimDepth(self, ownerSHA, inputs.marker)
		}
		return selected, self, ownerSHA, true, err
	}
	if supplied := inputs.realGo; supplied != "" {
		if !filepath.IsAbs(supplied) {
			return goExecutable{}, self, ownerSHA, false, unsupported("captured Go path is not absolute")
		}
		selected, err := selectGo(supplied)
		if err == nil && isGoShimDirectory(filepath.Dir(selected.path), inputs.shim) {
			err = unsupported("captured Go path points into shim directory")
		}
		return selected, self, ownerSHA, false, err
	}
	for _, directory := range filepath.SplitList(inputs.path) {
		if !filepath.IsAbs(directory) || isGoShimDirectory(directory, inputs.shim) {
			continue
		}
		candidate := filepath.Join(directory, executableName("go"))
		selected, err := selectGo(candidate)
		if err == nil && !isGoShimDirectory(filepath.Dir(selected.path), inputs.shim) {
			return selected, self, ownerSHA, false, nil
		}
	}
	return goExecutable{}, self, ownerSHA, false, unsupported("no real Go outside owner/shim identities on PATH")
}
func isGoShimDirectory(path, shim string) bool {
	if strings.HasPrefix(filepath.Base(path), "weft-build-context-") {
		return true
	}
	return shim != "" && filepath.Clean(path) == filepath.Dir(shim)
}

func writeGoOwnerBinding(root *os.Root, compiler goExecutable, ownerSHA string) error {
	raw, err := json.Marshal(goOwnerBinding{Schema: 1, GoPath: compiler.path, GoSHA: compiler.digest, OwnerSHA: ownerSHA})
	if err != nil {
		return err
	}
	return root.WriteFile(goBindingFile, raw, 0600)
}

// Read-only Go probes must never re-enter any copy of this owner. The marker
// is deliberately confined to probes, not inherited by legitimate test builds.
func goProbeEnvironment(environment []string) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ownerSHA, err := fileDigest(self)
	if err != nil {
		return nil, err
	}
	depth := 1
	marker := environmentValue(environment, goRecursionEnv)
	if markerForOwner(marker, ownerSHA) {
		_, suffix, _ := strings.Cut(marker, ":")
		if n, err := strconv.Atoi(suffix); err == nil {
			depth = n + 1
		}
	}
	return replaceEnv(environment, goRecursionEnv, ownerSHA+":"+strconv.Itoa(depth)), nil
}

// This observation is opt-in through a file in the private test-owned directory.
// Real invocations neither create this opt-in nor pay a write per command.
func observeShimDepth(self, ownerSHA, marker string) error {
	root, err := privateGoDirectory(filepath.Dir(self))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.ReadFile("observe-depth"); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	depth := 1
	if markerForOwner(marker, ownerSHA) {
		_, suffix, _ := strings.Cut(marker, ":")
		if n, err := strconv.Atoi(suffix); err == nil {
			depth = n + 1
		}
	}
	return root.WriteFile("depth", []byte(strconv.Itoa(depth)), 0600)
}
