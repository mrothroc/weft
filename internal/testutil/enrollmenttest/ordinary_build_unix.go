//go:build unix

package enrollmenttest

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const ordinaryDumpEnv = "WEFT_ENROLLMENT_OVERLAY_DUMP_DIR"

// OrdinaryBinary publishes the one verified ordinary enrollment recipe for the test process.
func OrdinaryBinary(t *testing.T) string {
	t.Helper()
	path, err := cliartifact.AcquireEnrollmentFixture(cliartifact.EnrollmentOverlay, func(dir string) (string, error) {
		repo, err := cliartifact.AbsRepositoryPath(".")
		if err != nil {
			return "", err
		}
		inputs := enrollmentCompilerInputs()
		base, err := normalizeOrdinaryBase(repo, OverlayBase(t, inputs))
		if err != nil {
			return "", err
		}
		return buildOrdinaryRecipe(t, repo, base, func(changes map[string][]byte, proof *mutationProof) (string, error) {
			path, err := compileOverlay(t, t.Context(), repo, dir, changes, base, inputs)
			if err != nil {
				return "", err
			}
			return path, proof.report(t, path)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func enrollmentCompilerInputs() Inputs {
	return clearFaultEnvironment(Inputs{Inputs: runtimepath.Inputs{Environment: cliartifact.CompilerEnvironment()}}).WithEnv(ordinaryDumpEnv, nil).WithEnv(mutationEnv, nil)
}

func normalizeOrdinaryBase(repo string, base map[string]string) (map[string]string, error) {
	physical, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return nil, err
	}
	absolute := func(path string) string {
		if !filepath.IsAbs(path) {
			return filepath.Join(repo, path)
		}
		return filepath.Clean(path)
	}
	normalized := make(map[string]string, len(base))
	for source, replacement := range base {
		if replacement == "" {
			return nil, fmt.Errorf("ordinary enrollment mutant cannot delete %q", source)
		}
		source = absolute(source)
		if resolved, err := filepath.EvalSymlinks(source); err == nil {
			source = resolved
			rel, err := filepath.Rel(physical, resolved)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				source = filepath.Join(repo, rel)
			}
		}
		if _, exists := normalized[source]; exists {
			return nil, fmt.Errorf("duplicate ordinary enrollment mutant source %q", source)
		}
		normalized[source] = absolute(replacement)
	}
	return normalized, nil
}

func buildOrdinaryRecipe(t *testing.T, repo string, base map[string]string, compile func(map[string][]byte, *mutationProof) (string, error)) (string, error) {
	t.Helper()
	recipe := &ordinaryComposition{repo: repo, base: base, files: map[string]*recipeSource{}}
	recipe.ordinaryFaults()
	if recipe.err != nil {
		return "", recipe.err
	}
	changes := map[string][]byte{}
	for name, s := range recipe.files {
		changes[name] = []byte(s.source)
	}
	// Mutate the composed fault sources before the natural recorder rewrites
	// them. The recorder re-renders files from the composition and duplicates
	// and reformats function bodies, so a later mutation would be overwritten
	// or reach only the copy its anchor happens to match. An anchor that only
	// the recorder adds is mutated once after it.
	proof, err := mutateEnrollmentStage(cliartifact.EnrollmentOverlay, changes, true)
	if err != nil {
		return "", err
	}
	if proof != nil {
		recipe.files[proof.key].source = string(changes[proof.key])
	}
	addOrdinaryRecorder(t, recipe, changes)
	if recipe.err != nil {
		return "", recipe.err
	}
	if proof == nil {
		if proof, err = mutateEnrollmentReplacement(cliartifact.EnrollmentOverlay, changes); err != nil {
			return "", err
		}
	}
	proof.recompiled(changes)
	for name, raw := range changes {
		if _, err := parser.ParseFile(token.NewFileSet(), name, raw, parser.AllErrors); err != nil {
			return "", fmt.Errorf("%s replacement syntax for %s: %w", ordinaryRecipe, name, err)
		}
	}
	if err := dumpOrdinaryRecipe(repo, os.Getenv(ordinaryDumpEnv), recipe.files, changes); err != nil {
		return "", err
	}
	return compile(changes, proof)
}

func dumpOrdinaryRecipe(repo, directory string, sources map[string]*recipeSource, changes map[string][]byte) (err error) {
	if directory == "" {
		return nil
	}
	if !filepath.IsAbs(directory) {
		return fmt.Errorf("%s requires an absolute private directory", ordinaryDumpEnv)
	}
	parent, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return err
	}
	physicalRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(physicalRepo, parent)
	if err != nil {
		return err
	}
	if rel == "." || !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
		return fmt.Errorf("%s directory must be outside the repository", ordinaryDumpEnv)
	}
	for _, component := range strings.Split(parent, string(filepath.Separator)) {
		if component == ".weft" {
			return fmt.Errorf("%s directory must be outside .weft", ordinaryDumpEnv)
		}
	}
	info, err := os.Stat(parent) // #nosec G703 -- the operator's opt-in dump directory, resolved and refused above unless it is absolute and outside the repository and .weft.
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return fmt.Errorf("%s requires a 0700 directory", ordinaryDumpEnv)
	}
	output, err := os.MkdirTemp(parent, ordinaryRecipe+"-")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(output)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	for name, raw := range changes {
		target := filepath.Join("sources", name)
		if err = root.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err = root.WriteFile(target, raw, 0600); err != nil {
			return err
		}
	}
	diffs := map[string][]anchorEdit{}
	for name, source := range sources {
		diffs[name] = source.edits
	}
	raw, err := json.MarshalIndent(diffs, "", "  ")
	if err != nil {
		return err
	}
	return root.WriteFile("anchor-diffs.json", append(raw, '\n'), 0600)
}
