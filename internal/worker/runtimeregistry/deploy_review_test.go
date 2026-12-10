package runtimeregistry

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestGeneratedPathsCapturedRuntime(t *testing.T) {
	t.Setenv(runtimepath.Env, "")
	for _, override := range []string{"", filepath.Join(t.TempDir(), "captured-runtime"), filepath.Join(t.TempDir(), "captured-runtime") + string(filepath.Separator) + "."} {
		r, err := NewWithInputs(runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: override})
		if err != nil {
			t.Fatal(err)
		}
		paths := r.GeneratedPaths("worker-id")
		if slices.Contains(paths, "") || slices.Contains(paths, ".") {
			t.Errorf("invalid generated paths: %q", paths)
		}
		if override != "" && !slices.Contains(paths, override) {
			t.Errorf("captured runtime absent: %q", paths)
		}
	}
}

func TestGeneratedPathsCapturedRuntimeIgnoresAmbient(t *testing.T) {
	ambient := filepath.Join(t.TempDir(), "ambient-runtime")
	t.Setenv(runtimepath.Env, ambient)
	for _, captured := range []string{"", filepath.Join(t.TempDir(), "captured-runtime")} {
		r, err := NewWithInputs(runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: captured})
		if err != nil {
			t.Fatal(err)
		}
		paths := r.GeneratedPaths("worker-id")
		if captured != "" && !slices.Contains(paths, captured) {
			t.Error("captured selection absent")
		}
		if slices.Contains(paths, ambient) || slices.Contains(paths, filepath.Base(ambient)) {
			t.Error("ambient selection leaked into explicit registry")
		}
	}
}

func TestGeneratedPathsEmptyRuntime(t *testing.T) {
	t.Setenv(runtimepath.Env, "")
	r, err := NewWithInputs(runtimepath.Inputs{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	paths := r.GeneratedPaths("worker-id")
	if slices.Contains(paths, "") || slices.Contains(paths, ".") {
		t.Errorf("empty/dot entry in default paths: %q", paths)
	}
}

// TestGeneratedPathsCapturedRuntimeRawSpelling proves the RAW supplied spelling
// is carried into the generated inventory. The runtime resolver canonicalizes a
// symlinked parent for the on-disk root, so the raw alias spelling must remain in
// GeneratedPaths or redaction would miss the operator-typed path.
func TestGeneratedPathsCapturedRuntimeRawSpelling(t *testing.T) {
	t.Setenv(runtimepath.Env, "")
	parent := t.TempDir()
	physical := filepath.Join(parent, "physical")
	if err := os.Mkdir(physical, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	for i, raw := range []string{
		filepath.Join(link, "pool-raw"),
		link + string(filepath.Separator) + "." + string(filepath.Separator) + "pool-uncleaned",
	} {
		if err := os.Mkdir(raw, 0o700); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		r, err := NewWithInputs(runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: raw})
		if err != nil {
			t.Fatal(err)
		}
		paths := r.GeneratedPaths("worker-id")
		if !slices.Contains(paths, raw) {
			t.Errorf("raw supplied runtime spelling %q absent from %q", raw, paths)
		}
	}
}
