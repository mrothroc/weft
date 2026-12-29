package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/workspacefixture"
)

// copyHostHarness copies the real runner and its current module-local import
// closure. A fixed list silently goes stale when the runner gains an import.
// Workspace modules remain real dependencies, using the checkout's pinned
// module graph; no runtime isolation implementation is substituted in the fixture.
func copyHostHarness(t *testing.T, root string) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspacefixture.Copy(repo, root); err != nil {
		t.Fatal(err)
	}

	write := func(name string, data []byte) {
		t.Helper()
		path := filepath.Join(root, name)
		relative, err := filepath.Rel(root, path)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			t.Fatalf("fixture source outside temporary root: %s", name)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		} // #nosec G703 -- Containment is checked above; root is the caller's owned t.TempDir.
	}
	copySource := func(name string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil {
			t.Fatal(err)
		} // #nosec G703 -- Names come from Go's package metadata for this checkout.
		write(name, data)
	}
	const runner = "test/e2e/internal/e2eutil/main.go"
	copySource(runner)
	// Listing a file follows its imports without pulling in unrelated harness
	// helpers. The fixture supplies only the existing watchdog substitute.
	for _, patterns := range [][]string{
		{filepath.Join(repo, runner)},
		{"./tools/e2e-test", "./tools/cli-test-build-context"},
	} {
		cmd := exec.Command("go", append([]string{"list", "-deps", "-json"}, patterns...)...)
		cmd.Dir = repo
		cmd.Env = append(cmd.Environ(), "GOWORK="+filepath.Join(repo, "go.work"))
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		data, err := cmd.Output()
		if err != nil {
			t.Fatalf("list runner dependencies: %v\n%s", err, &stderr)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		for {
			var pkg struct {
				Dir                                                                                                                 string
				Module                                                                                                              *struct{ Path string }
				GoFiles, CgoFiles, CFiles, CXXFiles, MFiles, HFiles, FFiles, SFiles, SwigFiles, SwigCXXFiles, SysoFiles, EmbedFiles []string
			}
			err := decoder.Decode(&pkg)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if pkg.Module == nil || pkg.Module.Path != "wefthq.dev/weft" {
				continue
			}
			relative, err := filepath.Rel(repo, pkg.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				t.Fatalf("module dependency outside checkout: %s", pkg.Dir)
			}
			for _, files := range [][]string{pkg.GoFiles, pkg.CgoFiles, pkg.CFiles, pkg.CXXFiles, pkg.MFiles, pkg.HFiles, pkg.FFiles, pkg.SFiles, pkg.SwigFiles, pkg.SwigCXXFiles, pkg.SysoFiles, pkg.EmbedFiles} {
				for _, name := range files {
					copySource(filepath.Join(relative, name))
				}
			}
		}
	}
	// make test runs its parallel leg through the CPU limiter's entry point. The
	// fixture sets WEFT_CHECK_NO_CPU_LIMIT, so the script runs the command directly
	// and never waits for a host-wide slot.
	copySource("tools/check-cpu-budget/run")
	copySource("Makefile")
}
