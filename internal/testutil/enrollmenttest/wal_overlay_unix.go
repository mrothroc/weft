//go:build unix

package enrollmenttest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// BuildWALOverlay publishes one verified driver with a private SQLite module.
func BuildWALOverlay(t *testing.T) string {
	t.Helper()
	path, err := cliartifact.AcquireEnrollmentFixture(cliartifact.EnrollmentWAL, func(dir string) (string, error) {
		return buildWALOverlay(t, dir, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func buildWALOverlay(t *testing.T, dir string, changes map[string][]byte) (string, error) {
	t.Helper()
	if changes == nil {
		changes = map[string][]byte{}
	}
	return composeWAL(t, dir, changes)
}

func compileWAL(t *testing.T, dir, sqliteCopy string, changes map[string][]byte, replace map[string]string, env []string) (string, error) {
	t.Helper()
	repo, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, err := ReadFixtureFile(filepath.Join(repo, name))
		if err != nil {
			return "", err
		}
		if name == "go.mod" {
			raw, err = cliartifact.WALModuleManifest(repo, raw)
			if err != nil {
				return "", err
			}
			raw = append(raw, []byte("\nreplace modernc.org/sqlite => "+strconv.Quote(sqliteCopy)+"\n")...)
		}
		if err := root.WriteFile(name, raw, 0600); err != nil {
			return "", err
		}
	}
	for name, raw := range changes {
		leaf := strings.ReplaceAll(name, string(filepath.Separator), "_")
		if err := root.WriteFile(leaf, raw, 0600); err != nil {
			return "", err
		}
		source := name
		if !filepath.IsAbs(source) {
			source = filepath.Join(repo, name)
		}
		replace[source] = filepath.Join(dir, leaf)
	}
	raw, err := json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		return "", err
	}
	if err := root.WriteFile("overlay.json", raw, 0600); err != nil {
		return "", err
	}
	binary := filepath.Join(dir, "fixture.test")
	cmd := cliartifact.OwnedGoCommand(t, t.Context(), "test", "-c", "-p", "2", "-modfile", filepath.Join(dir, "go.mod"), "-overlay", filepath.Join(dir, "overlay.json"), "-o", binary, "./internal/cli")
	cmd.Dir = repo
	cmd.Env = append(env, "GOWORK=off")
	if out, err := cliartifact.RunCLICompileContext(t.Context(), cmd, cliartifact.EnrollmentWAL); err != nil {
		return "", fmt.Errorf("build private WAL overlay: %w %s", err, out)
	}
	return binary, nil
}
