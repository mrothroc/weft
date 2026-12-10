package skillmetadata

import (
	"os"
	"strings"
	"testing"
)

const testManifest = "name: fixture\nbundle:\n  skills:\n    - id: a\n      path: skills/a.md\n      description: stale\n"
const testSource = "---\ndescription: canonical\n---\n# Body\n"

func TestCorpusMismatchAndGeneration(t *testing.T) {
	root := t.TempDir()
	path := fixtureFile(t, root, "plugins/newcomer/plugin.yaml", testManifest)
	fixtureFile(t, root, "plugins/newcomer/skills/a.md", testSource)
	findings, err := CheckRoot(root)
	if err != nil || len(findings) != 1 || !strings.Contains(findings[0], "fixture/a") {
		t.Fatalf("findings=%v err=%v", findings, err)
	}
	before, _ := os.ReadFile(path)
	if string(before) != testManifest {
		t.Fatal("check repaired source")
	}
	if _, err := GenerateRoot(root, ""); err != nil {
		t.Fatal(err)
	}
	findings, err = CheckRoot(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("findings=%v err=%v", findings, err)
	}
}

func TestStagedCopiesCompareToCanonicalSource(t *testing.T) {
	root := t.TempDir()
	fixtureFile(t, root, "plugins/newcomer/plugin.yaml", strings.ReplaceAll(testManifest, "stale", "canonical"))
	fixtureFile(t, root, "plugins/newcomer/skills/a.md", testSource)
	fixtureFile(t, root, "internal/plugin/bundled/staged/fixture/plugin.yaml", testManifest)
	fixtureFile(t, root, "internal/plugin/bundled/staged/fixture/skills/a.md", strings.ReplaceAll(testSource, "canonical", "stale"))
	findings, err := CheckRoot(root)
	if err != nil || len(findings) != 2 {
		t.Fatalf("stale pair findings=%v err=%v", findings, err)
	}
}

func TestEmptyCorpusRefuses(t *testing.T) {
	if _, err := CheckRoot(t.TempDir()); err == nil {
		t.Fatal("empty corpus passed")
	}
}
