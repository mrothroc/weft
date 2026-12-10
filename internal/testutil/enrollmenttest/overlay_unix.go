//go:build unix

package enrollmenttest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func BuildOverlay(t *testing.T, changes map[string][]byte, supplied ...Inputs) string {
	inputs := inputsOrCapture(supplied)
	t.Helper()
	repo, e := cliartifact.AbsRepositoryPath(".")
	if e != nil {
		t.Fatal(e)
	}
	path, e := compileOverlay(t, context.Background(), repo, t.TempDir(), changes, OverlayBase(t, inputs), inputs)
	if e != nil {
		t.Fatal(e)
	}
	return path
}

func compileOverlay(t *testing.T, ctx context.Context, repo, dir string, changes map[string][]byte, base map[string]string, inputs Inputs) (string, error) {
	replace := make(map[string]string, len(base)+len(changes))
	for name, source := range base {
		replace[name] = source
	}
	for name, raw := range changes {
		dst := filepath.Join(dir, strings.ReplaceAll(name, string(filepath.Separator), "_"))
		if e := os.WriteFile(dst, raw, 0600); e != nil {
			return "", e
		}
		source := name
		if !filepath.IsAbs(source) {
			source = filepath.Join(repo, name)
		}
		replace[source] = dst
	}
	raw, e := json.Marshal(struct{ Replace map[string]string }{replace})
	if e != nil {
		return "", e
	}
	overlay := filepath.Join(dir, "overlay.json")
	if e = os.WriteFile(overlay, raw, 0600); e != nil {
		return "", e
	}
	binary := filepath.Join(dir, "fixture.test")
	cmd := cliartifact.OwnedGoCommand(t, nil, "test", "-c", "-p", "1", "-overlay", overlay, "-o", binary, "./internal/cli")
	cmd.Dir = repo
	cmd.Env = inputs.Environ()
	if out, e := cliartifact.RunCLICompileContext(ctx, cmd, cliartifact.EnrollmentOverlay); e != nil {
		return "", fmt.Errorf("build fault overlay: %w %s", e, out)
	}
	return binary, nil
}

// Nested fixture builds retain the independently applied private mutant.
func OverlayBase(t *testing.T, supplied ...Inputs) map[string]string {
	inputs := inputsOrCapture(supplied)
	t.Helper()
	replace := map[string]string{}
	if path := inputs.Getenv("GO_WEFT_ENROLL_MUTANT_OVERLAY"); path != "" {
		raw, e := ReadFixtureFile(path)
		if e != nil {
			t.Fatal(e)
		}
		var overlay struct{ Replace map[string]string }
		if e = json.Unmarshal(raw, &overlay); e != nil {
			t.Fatal(e)
		}
		for name, target := range overlay.Replace {
			replace[name] = target
		}
	}
	return replace
}
