package cliartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const contextEnv = "GO_WEFT_CLI_BUILD_CONTEXT"
const realGoEnv = "GO_WEFT_CLI_REAL_GO"

// Optional operator gate; inherited by compiler children. Ordinary checkouts do
// not depend on an operator-specific worktree or .lane directory.
func waitGo() error {
	path := os.Getenv("GO_WEFT_CLI_GO_LOCK")
	if path == "" {
		return nil
	}
	for {
		raw, err := readSelectedInput(path)
		if err != nil {
			return err
		}
		fields := strings.Fields(string(raw))
		if len(fields) > 0 && fields[0] == "FREE" {
			return nil
		}
		if len(fields) == 0 || fields[0] != "HELD" {
			return fmt.Errorf("unknown M1 lock state")
		}
		time.Sleep(30 * time.Second)
	}
}
func goOutput(ctx context.Context, program goExecutable, dir string, env []string, args ...string) ([]byte, error) {
	if len(args) < 3 || args[0] != "env" || args[1] != "-json" {
		return nil, unsupported("bootstrap compiler may only query its build environment")
	}
	names := args[2:]
	// The only optional query flag is the read-only configured-value filter.
	if len(names) > 1 && names[0] == "-changed" {
		names = names[1:]
	}
	for _, name := range names {
		if name == "" || strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
			return nil, unsupported("bootstrap compiler query contains an option")
		}
	}
	if err := waitGo(); err != nil {
		return nil, err
	}
	if err := program.validate(); err != nil {
		return nil, err
	}
	var err error
	cmd := exec.CommandContext(ctx, program.path, args...)
	cmd.Dir = dir
	cmd.Env, err = goProbeEnvironment(env)
	if err != nil {
		return nil, err
	}
	out, err := cmd.CombinedOutput()
	if bytes.Contains(bytes.ToLower(out), []byte("operation not permitted")) || bytes.Contains(bytes.ToLower(out), []byte("permission denied")) {
		return nil, fmt.Errorf("BLOCKED: %s %v: %s", program.path, args, out)
	}
	if err != nil {
		return nil, fmt.Errorf("%s %v: %w\n%s", program.path, args, err, out)
	}
	return out, nil
}
func fileDigest(path string) (string, error) {
	return verifiedDigests.digest(path, "")
}

func sourceDigest(root string) (string, error) {
	directory, err := os.MkdirTemp("", "weft-source-context-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	git, err := captureSourceGit(filepath.Join(directory, "home"))
	if err != nil {
		return "", err
	}
	return sourceDigestWithGit(context.Background(), root, git)
}
func sourceDigestWithGit(ctx context.Context, root string, git sourceGit) (string, error) {
	names, err := git.names(ctx, root)
	if err != nil {
		return "", err
	}

	return sourceDigestFromNames(root, names, nil)
}

func sourceDigestFromNames(root string, names []byte, proof *sourceByteProof) (string, error) {
	proofMetrics.sourceHashes.Add(1)
	h := sha256.New()
	for _, name := range strings.Split(string(names), "\x00") {
		if name == "" {
			continue
		}
		path := filepath.Join(root, name)
		var raw []byte
		var err error
		if proof != nil && proof.complete {
			raw, err = proof.capture(path)
		} else {
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			return "", err
		}
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func splitFlags(raw string) ([]string, error) {
	fields := []string{}
	for len(strings.TrimSpace(raw)) > 0 {
		raw = strings.TrimSpace(raw)
		if raw[0] == '\'' || raw[0] == '"' {
			quote := raw[0]
			end := strings.IndexByte(raw[1:], quote)
			if end < 0 {
				return nil, unsupported("unclosed GOFLAGS quote")
			}
			fields = append(fields, raw[1:end+1])
			raw = raw[end+2:]
			if raw != "" && !strings.ContainsRune(" \t\r\n", rune(raw[0])) {
				return nil, unsupported("GOFLAGS quoted token boundary")
			}
			continue
		}
		end := strings.IndexAny(raw, " \t\r\n")
		if end < 0 {
			fields = append(fields, raw)
			break
		}
		fields = append(fields, raw[:end])
		raw = raw[end:]
	}
	return fields, nil
}
func CaptureBuildContext(ctx context.Context, cwd, goPath string, args []string) (BuildContext, error) {
	directory, err := os.MkdirTemp("", "weft-source-capture-*")
	if err != nil {
		return BuildContext{}, err
	}
	git, err := captureSourceGit(filepath.Join(directory, "home"))
	if err != nil {
		_ = os.RemoveAll(directory)
		return BuildContext{}, err
	}
	stop := context.AfterFunc(ctx, func() { _ = os.RemoveAll(directory) })
	c, err := captureBuildContext(ctx, cwd, goPath, args, git)
	if err != nil {
		stop()
		_ = os.RemoveAll(directory)
	}
	return c, err
}
func captureBuildContext(ctx context.Context, cwd, goPath string, args []string, git sourceGit) (BuildContext, error) {
	c := BuildContext{SourceGit: git, Schema: 1, Cwd: cwd, Go: goPath, CommandFlags: append([]string(nil), args...), Inputs: map[string]string{}}
	toolNames := []string{"CC", "CXX", "PKG_CONFIG"}
	processConfigured := map[string]bool{}
	// Capture process settings once. Go itself cannot parse a nonempty compiler
	// command with no executable field, so refuse that configured case first.
	for _, name := range toolNames {
		value := os.Getenv(name)
		processConfigured[name] = value != ""
		if processConfigured[name] && len(strings.Fields(value)) == 0 {
			return c, unsupported("unresolved compiler executable " + name)
		}
	}

	raw, err := git.output(ctx, cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return c, err
	}
	c.Root = strings.TrimSpace(string(raw))
	c.GoSHA, err = fileDigest(goPath)
	if err != nil {
		return c, err
	}
	c.SourceSHA, err = sourceDigestWithGit(ctx, c.Root, c.SourceGit)
	if err != nil {
		return c, err
	}
	c.EnvironmentFlags, err = splitFlags(os.Getenv("GOFLAGS"))
	if err != nil {
		return c, err
	}
	c.CompilerEnvironmentFlags, _, err = classifyFlags(c.EnvironmentFlags)
	if err != nil {
		return c, err
	}
	c.CompilerFlags, _, err = classifyFlags(args)
	if err != nil {
		return c, err
	}
	combined := append(append([]string{}, c.EnvironmentFlags...), args...)
	_, c.Mode, err = classifyFlags(combined)
	if err != nil {
		return c, err
	}
	vars := []string{"GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED", "GOEXPERIMENT", "GOTOOLCHAIN", "GOROOT", "GOTOOLDIR", "GOENV", "GOWORK", "GOMOD", "GOARM64", "GOAMD64", "GO386", "GOARM", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64", "GOWASM", "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_FFLAGS", "CGO_LDFLAGS", "PKG_CONFIG"}
	selected, err := selectGo(goPath)
	if err != nil {
		return c, err
	}
	if selected.digest != c.GoSHA {
		return c, unsupported("Go executable changed during context capture")
	}
	envRaw, err := goOutput(ctx, selected, cwd, os.Environ(), append([]string{"env", "-json"}, vars...)...)
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(envRaw, &c.BuildEnvironment); err != nil {
		return c, err
	}
	if _, err := fixedGo(c.Go, c.BuildEnvironment["GOROOT"], c.GoSHA); err != nil {
		return c, err
	}
	for _, name := range []string{"GOENV", "GOWORK", "GOMOD"} {
		path := c.BuildEnvironment[name]
		if path == "" || path == "off" {
			continue
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			c.Inputs[path] = ""
			continue
		}
		hash, err := fileDigest(path)
		if err != nil {
			return c, err
		}
		c.Inputs[path] = hash
	}
	for _, tool := range []string{"compile", "asm", "link"} {
		path := filepath.Join(c.BuildEnvironment["GOTOOLDIR"], executableName(tool))
		hash, err := fileDigest(path)
		if err != nil {
			return c, err
		}
		c.Inputs[path] = hash
	}
	changedRaw, err := goOutput(ctx, selected, cwd, os.Environ(), "env", "-json", "-changed", "CC", "CXX", "PKG_CONFIG")
	if err != nil {
		return c, err
	}
	var changed map[string]string
	if err := json.Unmarshal(changedRaw, &changed); err != nil {
		return c, err
	}
	for _, name := range toolNames {
		fields := strings.Fields(c.BuildEnvironment[name])
		executable := ""
		if len(fields) > 0 {
			executable = fields[0]
		}
		path, err := exec.LookPath(executable)
		if err != nil {
			// Nonempty process values cover explicit defaults; go env -changed also
			// identifies non-default persisted GOENV settings. Neither depends on cgo.
			_, configuredInGoEnv := changed[name]
			if processConfigured[name] || configuredInGoEnv {
				return c, unsupported("unresolved compiler executable " + name)
			}
			if c.UnresolvedTools == nil {
				c.UnresolvedTools = map[string]string{}
			}
			c.UnresolvedTools["unresolved:"+name] = executable
			continue
		}
		hash, err := fileDigest(path)
		if err != nil {
			return c, err
		}
		c.Inputs[path] = hash
	}

	for _, token := range append(c.CompilerEnvironmentFlags, c.CompilerFlags...) {
		name, value, _ := strings.Cut(strings.TrimPrefix(token, "-"), "=")
		if name == "toolexec" && value != "" {
			return c, unsupported("toolexec requires an executable-and-argv attestation adapter")
		}
		if name != "overlay" && name != "modfile" && name != "pgo" {
			continue
		}
		if value == "auto" || value == "off" {
			continue
		}
		path := value
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		hash, err := fileDigest(path)
		if err != nil {
			return c, err
		}
		c.Inputs[path] = hash
		if name == "overlay" {
			replacements, err := readOverlay(path, cwd)
			if err != nil {
				return c, err
			}
			for _, replacement := range replacements {
				hash, err := fileDigest(replacement)
				if err != nil {
					return c, err
				}
				c.Inputs[replacement] = hash
			}
		}
		if name == "modfile" {
			sum := strings.TrimSuffix(path, ".mod") + ".sum"
			if _, err := os.Stat(sum); err == nil {
				hash, err := fileDigest(sum)
				if err != nil {
					return c, err
				}
				c.Inputs[sum] = hash
			} else if os.IsNotExist(err) {
				c.Inputs[sum] = ""
			} else {
				return c, err
			}
		}
	}
	for _, flags := range [][]string{c.CompilerEnvironmentFlags, c.CompilerFlags} {
		for i, flag := range flags {
			name, value, _ := strings.Cut(flag, "=")
			if (name == "-overlay" || name == "-modfile" || name == "-pgo") && value != "auto" && value != "off" && !filepath.IsAbs(value) {
				flags[i] = name + "=" + filepath.Join(cwd, value)
			}
		}
	}
	return c, nil
}
func readOverlay(path, cwd string) (map[string]string, error) {
	raw, err := readSelectedInput(path)
	if err != nil {
		return nil, err
	}
	var config struct{ Replace map[string]string }
	if err = json.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	result := map[string]string{}
	for original, replacement := range config.Replace {
		if replacement == "" {
			return nil, unsupported("overlay deletion needs a declared source delta")
		}
		if !filepath.IsAbs(original) {
			original = filepath.Join(cwd, original)
		}
		if !filepath.IsAbs(replacement) {
			replacement = filepath.Join(cwd, replacement)
		}
		result[original] = replacement
	}
	return result, nil
}
func readBuildHandoff() (BuildContext, error) {
	var c BuildContext
	path := os.Getenv(contextEnv)
	if path == "" || compiledBuildContext == "" {
		return c, unsupported("missing handoff; use tools/cli-test-build-context -- test <original flags/packages>")
	}
	raw, err := readSelectedInput(path)
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		return c, err
	}
	if c.Schema != 1 || contextDigest(c) != compiledBuildContext {
		return c, unsupported("compiled context/manifest mismatch")
	}
	return c, nil
}
func loadBuildContext() (BuildContext, error) {
	c, err := readBuildHandoff()
	if err != nil {
		return c, err
	}
	return c, validateBuildContext(c, compiledBuildContext)
}
func validateBuildContext(c BuildContext, compiled string) error {
	return validateBuildInputs(c, compiled, true)
}

func validateBuildInputs(c BuildContext, compiled string, checkSource bool) error {
	if c.Schema != 1 || contextDigest(c) != compiled {
		return unsupported("compiled context/manifest mismatch")
	}
	hash, err := verifyFileDigest(c.Go, c.GoSHA)
	if err != nil || hash != c.GoSHA {
		return unsupported("Go executable changed")
	}
	if checkSource {
		if err := validateSourceOnce(c); err != nil {
			return err
		}
	}
	for entry, executable := range c.UnresolvedTools {
		name := strings.TrimPrefix(entry, "unresolved:")
		if entry != "unresolved:"+name || (name != "CC" && name != "CXX" && name != "PKG_CONFIG") {
			return unsupported("invalid unresolved tool entry")
		}
		fields := strings.Fields(c.BuildEnvironment[name])
		captured := ""
		if len(fields) > 0 {
			captured = fields[0]
		}
		if captured != executable {
			return unsupported("unresolved tool differs from captured environment")
		}
		if _, err := exec.LookPath(executable); err == nil {
			return unsupported("previously unresolved tool appeared: " + name)
		}
	}
	for path, expected := range c.Inputs {
		// Empty digest records required absence, never an unhashed input.
		if expected == "" {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				return unsupported("previously absent build input appeared: " + path)
			}
			continue
		}
		actual, err := verifyFileDigest(path, expected)
		if err != nil || actual != expected {
			return unsupported("build input changed: " + path)
		}
	}
	return nil
}

func captureGoExecutable(ctx context.Context, cwd, candidate string) (goExecutable, error) {
	return captureGoExecutableWithEnvironment(ctx, cwd, candidate, os.Environ())
}

func captureGoExecutableWithEnvironment(ctx context.Context, cwd, candidate string, inputEnvironment []string) (goExecutable, error) {
	selected, err := selectGo(candidate)
	if err != nil {
		return goExecutable{}, err
	}
	raw, err := goOutput(ctx, selected, cwd, inputEnvironment, "env", "-json", "GOROOT")
	if err != nil {
		return goExecutable{}, err
	}
	var environment map[string]string
	if err := json.Unmarshal(raw, &environment); err != nil {
		return goExecutable{}, err
	}
	return fixedGo(selected.path, environment["GOROOT"], selected.digest)
}
