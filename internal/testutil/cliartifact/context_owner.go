package cliartifact

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// RunGoCommand is the sole actual-argv owner, also used as the invocation-local go shim.
func RunGoCommand(args []string) int {
	for len(args) > 0 && (args[0] == "--" || args[0] == "go") {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "expected Go subcommand and original arguments")
		return 2
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	selected, executable, ownerSHA, isShim, err := recoverGoOwner()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	ledger, err := invocationLedger(isShim, executable, cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	realGo := selected.path
	var compiler goExecutable
	directory, err := os.MkdirTemp("", "weft-build-context-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer func() { _ = os.RemoveAll(directory) }()
	owned, err := os.OpenRoot(directory)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer func() { _ = owned.Close() }()
	// Beside the shim and beside context.json alike: both live in this directory.
	if ledger != "" {
		if err := writeLedgerSidecar(owned, ledger); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	environment := append([]string(nil), os.Environ()...)
	shimPath := executable
	if isShim {
		// Preserve the attested handoff spelling (e.g. /var versus /private/var
		// on macOS). Identity and real-Go recovery still come from the sibling
		// record, never this optional environment hint.
		if inherited := os.Getenv(shimEnv); inherited != "" {
			if resolved, err := filepath.EvalSymlinks(inherited); err == nil && resolved == executable {
				shimPath = inherited
			}
		}
	}
	if !isShim {
		name := "go"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path := filepath.Join(directory, name)
		shimPath = path
		raw, e := os.ReadFile(executable)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		if e = execproc.WriteExecutableIn(owned, name, raw, 0700); e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		if err := writeGoOwnerBinding(owned, selected, ownerSHA); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		environment = replaceEnv(environment, "PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	environment = replaceEnv(environment, realGoEnv, realGo)
	environment = replaceEnv(environment, shimEnv, shimPath)
	// An already-owned invocation keeps its nested fixture builders' original
	// recipes. The explicit driver replay supplies its own compiled handoff.
	if args[0] == "test" && os.Getenv(contextEnv) == "" && os.Getenv("GO_WEFT_CLI_COMPILE_REPLAY") != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		git, e := captureSourceGit(filepath.Join(directory, "source-home"))
		if e != nil {
			cancel()
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		c, e := captureBuildContext(ctx, cwd, realGo, args[1:], git)
		cancel()
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		compiler, e = fixedGo(c.Go, c.BuildEnvironment["GOROOT"], c.GoSHA)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		c.GoShim = shimPath
		if shimPath == "" {
			fmt.Fprintln(os.Stderr, unsupported("missing Go owner shim"))
			return 2
		}
		c.Inputs[shimPath], e = fileDigest(shimPath)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		manifest := filepath.Join(directory, "context.json")
		raw, e := json.Marshal(c)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		if e = owned.WriteFile("context.json", raw, 0600); e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		overlay, e := contextOverlay(c, directory)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			return 2
		}
		args = replaceOverlay(args, overlay)
		environment = replaceEnv(environment, contextEnv, manifest)
	}
	if err = waitGo(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if compiler.path == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		compiler, err = captureGoExecutable(ctx, cwd, realGo)
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	if err := waitGo(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := compiler.validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	cmd := exec.Command(compiler.path, args...) // #nosec G702 -- exec of the captured, digest-verified selected toolchain; validated immediately above
	cmd.Dir = cwd
	cmd.Env = environment
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err = cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if path := os.Getenv(recipeEnv); path != "" && os.Getenv("GO_WEFT_CLI_COMPILE_REPLAY") == "1" && args[0] == "test" {
		if err := recordCompile(path, realGo, cwd, environment, args); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	return 0
}
func replaceEnv(env []string, key, value string) []string {
	return replaceEnvForOS(env, key, value, runtime.GOOS)
}
func replaceEnvForOS(env []string, key, value, goos string) []string {
	result := []string{}
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !environmentNameEqual(name, key, goos) {
			result = append(result, entry)
		}
	}
	return append(result, key+"="+value)
}
func contextOverlay(c BuildContext, dir string) (string, error) {
	owned, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = owned.Close() }()
	replacements := map[string]string{}
	for _, flag := range append(append([]string{}, c.CompilerEnvironmentFlags...), c.CompilerFlags...) {
		if strings.HasPrefix(flag, "-overlay=") {
			path := strings.TrimPrefix(flag, "-overlay=")
			if !filepath.IsAbs(path) {
				path = filepath.Join(c.Cwd, path)
			}
			overlay, err := readOverlay(path, c.Cwd)
			if err != nil {
				return "", err
			}
			replacements = overlay
		}
	}
	source := filepath.Join(c.Root, "internal/testutil/cliartifact/build_context.go")
	if _, ok := replacements[source]; ok {
		return "", unsupported("provenance overlay collision")
	}
	generated := filepath.Join(dir, "build_context.go")
	if err := owned.WriteFile("build_context.go", []byte(fmt.Sprintf("package cliartifact\nconst compiledBuildContext = %q\n", contextDigest(c))), 0600); err != nil {
		return "", err
	}
	replacements[source] = generated
	raw, err := json.Marshal(struct{ Replace map[string]string }{replacements})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "overlay.json")
	if err = owned.WriteFile("overlay.json", raw, 0600); err != nil {
		return "", err
	}
	return path, nil
}
func replaceOverlay(args []string, path string) []string {
	result := []string{}
	i := 0
	for ; i < len(args); i++ {
		if args[i] == "-args" || args[i] == "--" {
			break
		}
		if args[i] == "-overlay" {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "-overlay=") {
			continue
		}
		result = append(result, args[i])
	}
	result = append(result, "-overlay="+path)
	return append(result, args[i:]...)
}
