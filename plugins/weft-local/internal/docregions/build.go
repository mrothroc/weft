package docregions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
)

// Bound a hung compiler even when the caller has no deadline. Compilation cost
// depends on the toolchain cache and host load, independently of execution time.
const generatorBuildTimeout = 5 * time.Minute

// generatorBuilds is private to one Verify/Sync. This lets isolated generation
// build from its own sources and reuse executables across independent runs.
type generatorBuilds struct {
	cache     gatecache.Paths
	root, dir string
	enabled   bool
	packages  map[string]generatorBuild
}

type generatorBuild struct {
	binary string
	err    error
}

func newGeneratorBuilds(root string, enabled bool) *generatorBuilds {
	return &generatorBuilds{root: root, enabled: enabled, packages: map[string]generatorBuild{}}
}

func (b *generatorBuilds) close() {
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
	}
}

// Only an unadorned local package is eligible. File lists, build flags, module
// versions, absolute Go executables and other commands retain their exact argv.
func localGoPackage(command []string) string {
	if len(command) < 3 || command[0] != "go" || command[1] != "run" || !strings.HasPrefix(command[2], "./") {
		return ""
	}
	pkg := command[2]
	clean := filepath.Clean(filepath.FromSlash(pkg))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || strings.HasSuffix(pkg, ".go") || strings.Contains(pkg, "...") || strings.Contains(pkg, "@") {
		return ""
	}
	return "./" + filepath.ToSlash(clean)
}

func (b *generatorBuilds) prepare(ctx context.Context, gen generator) (generator, *Finding) {
	pkg := localGoPackage(gen.Command)
	if !b.enabled || pkg == "" {
		return gen, nil
	}
	build, ok := b.packages[pkg]
	if !ok {
		build.binary, build.err = b.build(ctx, pkg)
		b.packages[pkg] = build
	}
	if build.err != nil {
		finding := operationalFinding("generator_build_failed", gen.Target, gen.ID,
			fmt.Sprintf("Cannot build package %q for generator %q: %v", pkg, gen.ID, build.err),
			"Check the build error and retry from the repository root.")
		return gen, &finding
	}
	gen.Command = append([]string{build.binary}, gen.Command[3:]...)
	return gen, nil
}

func (b *generatorBuilds) build(ctx context.Context, pkg string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if b.dir == "" {
		var err error
		b.dir, err = os.MkdirTemp("", "weft-doc-generators-*")
		if err != nil {
			return "", fmt.Errorf("create temporary build directory: %w", err)
		}
	}
	name := fmt.Sprintf("generator-%d", len(b.packages))
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(b.dir, name)
	result := execproc.Run(ctx, execproc.Spec{
		Binary: "go", Args: []string{"build", "-o", binary, pkg}, Dir: b.root,
		Timeout: generatorBuildTimeout, WaitDelay: execproc.CLIWaitDelay,
		Env: b.cache.Apply(stableEnvironment(b.root), b.root), ReplaceEnv: true, MaxCaptureBytes: generatorCaptureLimit,
	})
	if result.Class == execproc.Timeout {
		return "", fmt.Errorf("exceeded the %s build timeout", generatorBuildTimeout)
	}
	if result.StdoutTruncated || result.StderrTruncated {
		return "", fmt.Errorf("exceeded the %d-byte stdout/stderr capture limit", generatorCaptureLimit)
	}
	if result.Class != execproc.Success {
		return "", fmt.Errorf("%s", describeProcessFailure(result))
	}
	return binary, nil
}
