package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// UnsafeWritableRootError refuses a managed invocation whose writable path
// cannot safely pass through Codex's macOS Seatbelt policy generation.
type UnsafeWritableRootError struct {
	Root      string
	Character rune
}

func (e *UnsafeWritableRootError) Error() string {
	return fmt.Sprintf("unsafe writable root %q: character %U cannot safely pass through Codex's macOS Seatbelt policy", e.Root, e.Character)
}

func validateWritableRootCharacters(root string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	// Codex's protected-metadata regex interpolation breaks quoted paths.
	// Backslashes, controls and line separators are conservatively refused:
	// parsing alone does not prove the resulting policy matches the same path.
	for _, char := range root {
		if char == '"' || char == '\\' || unicode.IsControl(char) || char == '\u2028' || char == '\u2029' {
			return &UnsafeWritableRootError{Root: root, Character: char}
		}
	}
	return nil
}

type managedWorkspace struct {
	git       coreexecutor.ManagedWorkspaceGit
	overrides workspaceOverrides
}

func resolveManagedWorkspace(ctx context.Context, workspace, sandbox string) (*managedWorkspace, error) {
	if sandbox != defaultSandbox {
		return nil, nil
	}
	facts, err := coreexecutor.ResolveManagedWorkspaceGit(ctx, workspace)
	if err != nil || facts == nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	roots, err := managedGitRoots(ctx, *facts, home)
	if err != nil {
		return nil, fmt.Errorf("managed Git writable roots: %w", err)
	}
	docsMCP, err := docsOnlyMCPOverrideArgs()
	if err != nil {
		return nil, err
	}
	return &managedWorkspace{git: *facts, overrides: workspaceOverrides{roots: roots, docsMCP: docsMCP}}, nil
}

type workspaceOverrides struct {
	roots   []string
	docsMCP []string
}

func (m *managedWorkspace) launchOverrides() workspaceOverrides {
	if m == nil {
		return workspaceOverrides{}
	}
	return m.overrides
}

func (o workspaceOverrides) appendTo(args []string) []string {
	if len(o.roots) == 0 {
		return args
	}
	encoded, _ := json.Marshal(o.roots) // A slice of strings always encodes.
	args = append(args, "-c", "sandbox_workspace_write.writable_roots="+string(encoded))
	return append(args, o.docsMCP...)
}

// docsOnlyMCPOverrideArgs returns Codex `-c` overrides that register the
// state-free docs-only MCP server for a managed engine. The command is the
// absolute path of the running weft binary and the args select
// `mcp --docs-only`, using the same server name `weft install` writes for Codex
// (install.ServerName). The operator's own install entry keeps `weft mcp`.
func docsOnlyMCPOverrideArgs() ([]string, error) {
	binary, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve running weft binary: %w", err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return nil, fmt.Errorf("resolve running weft binary: %w", err)
	}
	command, err := json.Marshal(binary)
	if err != nil {
		return nil, err
	}
	args, err := json.Marshal([]string{"mcp", "--docs-only"})
	if err != nil {
		return nil, err
	}
	prefix := "mcp_servers." + install.ServerName
	return []string{
		"-c", prefix + ".command=" + string(command),
		"-c", prefix + ".args=" + string(args),
	}, nil
}

func managedGitRoots(ctx context.Context, facts coreexecutor.ManagedWorkspaceGit, home string) ([]string, error) {
	// Only a verified private execution clone in the enrolled workspace
	// area may have writable children under the default user state.
	var workspaceRoot string
	if layout, ok := runtimepath.AdhocLayoutFromContext(ctx); ok && facts.PrivateStore && !layout.Overridden {
		root, err := coreexecutor.CanonicalWorktreePath(layout.Workspaces())
		if err != nil {
			return nil, err
		}
		if pathContains(root, facts.CommonDir) && facts.CommonDir == filepath.Join(filepath.Dir(facts.RootDir), "execution.git") {
			workspaceRoot = root
		}
	}
	branch := filepath.FromSlash(facts.Branch)
	roots := []string{facts.GitDir, filepath.Join(facts.CommonDir, "objects"), filepath.Dir(filepath.Join(facts.CommonDir, branch)), filepath.Dir(filepath.Join(facts.CommonDir, "logs", branch))}
	if err := validateWritableRootCharacters(facts.RootDir); err != nil {
		return nil, err
	}
	for i, root := range roots {
		if err := validateWritableRootCharacters(root); err != nil {
			return nil, err
		}
		if err := validateGrantDirectory(facts.CommonDir, root); err != nil {
			return nil, err
		}
		if pathContains(root, facts.SourceRoot) {
			return nil, errors.New("git writable root overlaps a protected location")
		}
		for _, prior := range roots[:i] {
			if pathContains(prior, root) || pathContains(root, prior) {
				return nil, errors.New("git writable roots overlap")
			}
		}
	}
	if err := protectLogin(config.ConfigDir(home), roots, workspaceRoot); err != nil {
		return nil, err
	}
	return roots, nil
}

func pathContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Check every existing component below the already canonical common directory.
// Reflogs may be disabled: a missing suffix is allowed, never its wider ancestor.
func validateGrantDirectory(common, root string) error {
	if !utf8.ValidString(root) || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == common || !pathContains(common, root) {
		return errors.New("git writable root is outside the bounded common-directory children")
	}
	rel, err := filepath.Rel(common, root)
	if err != nil {
		return err
	}
	current := common
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		stat, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
			return errors.New("git writable root has a redirected or non-directory component")
		}
	}
	return nil
}

// prepareWorkerArgs adds the current invocation's managed overrides before
// the stdin marker. CLIExecutor owns recipe isolation and launch.
func prepareWorkerArgs(ctx context.Context, workspace string, args []string) ([]string, error) {
	if len(args) == 0 || args[len(args)-1] != "-" {
		return nil, errors.New("codex worker recipe must end with stdin marker \"-\"")
	}
	managed, err := resolveManagedWorkspace(ctx, workspace, defaultSandbox)
	if err != nil {
		return nil, err
	}
	args = managed.launchOverrides().appendTo(args[:len(args)-1])
	return append(args, "-"), nil
}
