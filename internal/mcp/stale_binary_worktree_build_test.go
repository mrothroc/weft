package mcp

import (
	"debug/buildinfo"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type developmentProbe struct {
	Freshness string `json:"freshness"`
	Reason    string `json:"reason"`
	Revision  string `json:"build_revision"`
	Source    string `json:"source_revision"`
	Modified  bool   `json:"build_modified"`
	Called    bool   `json:"handler_called"`
	Result    struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
}

func (f *developmentBuildFixture) build(t *testing.T, root, flags string, linked bool) developmentProbe {
	t.Helper()
	outputs := []string{"weft", "weft-local", "internal/plugin/bundled/staged/weft-local/bin/weft-local"}
	for _, output := range outputs {
		path := filepath.Join(root, output)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("output not fresh: %s: %v", path, err)
		}
	}
	f.run(t, root, []string{"GOFLAGS=" + flags}, "make", "build", "VERSION=0.0.0-dev")
	head := f.run(t, root, nil, "git", "rev-parse", "HEAD")
	for _, output := range outputs {
		path := filepath.Join(root, output)
		info, err := buildinfo.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: GoVersion=%s Main.Version=%s Settings=%v", output, info.GoVersion, info.Main.Version, info.Settings)
		if info.GoVersion != f.toolchain {
			t.Fatalf("built with unexpected Go: %s, want %s", info.GoVersion, f.toolchain)
		}
		settings := map[string]string{}
		for _, setting := range info.Settings {
			settings[setting.Key] = setting.Value
		}
		if linked {
			for _, key := range []string{"vcs", "vcs.revision", "vcs.time", "vcs.modified"} {
				if _, ok := settings[key]; ok {
					t.Errorf("linked output %s contains unsafe %s=%s", output, key, settings[key])
				}
			}
			if info.Main.Version != "(devel)" {
				t.Errorf("linked module version: %s", info.Main.Version)
			}
		} else if settings["vcs.revision"] != head || settings["vcs.modified"] != "false" || info.Main.Version == "(devel)" {
			t.Errorf("ordinary checkout must retain correct native provenance: %+v", info)
		}
	}
	var probe developmentProbe
	if err := json.Unmarshal([]byte(f.probe(t, root)), &probe); err != nil {
		t.Fatal(err)
	}
	return probe
}

func assertDevelopmentAdmission(t *testing.T, probe developmentProbe, head string) {
	t.Helper()
	if probe.Freshness != "current" || probe.Revision != head || probe.Source != head || probe.Modified || !probe.Called || probe.Result.IsError {
		t.Fatalf("want source-current admission at %s: %+v", head, probe)
	}
	if len(probe.Result.Content) != 2 {
		t.Fatalf("freshness envelope absent: %+v", probe)
	}
	var envelope struct {
		Freshness struct {
			State string `json:"freshness"`
			Mode  string `json:"evaluation_mode"`
			Scope string `json:"currency_scope"`
			PID   int    `json:"pid"`
		} `json:"daemon_freshness"`
	}
	if err := json.Unmarshal([]byte(probe.Result.Content[1].Text), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Freshness.State != "current" || envelope.Freshness.Mode != "source" || envelope.Freshness.Scope != "source_revision" || envelope.Freshness.PID <= 0 {
		t.Fatalf("guard not active in response envelope: %+v", envelope)
	}
}

func TestDevelopmentBuild_LinkedWorktreeProvenance(t *testing.T) {
	f := newDevelopmentBuildFixture(t)
	for _, root := range []string{f.nested, f.sibling} {
		assertDevelopmentAdmission(t, f.build(t, root, "", true), f.first)
	}
}

func TestDevelopmentBuild_LinkedWorktreeGOFLAGSTrue(t *testing.T) {
	f := newDevelopmentBuildFixture(t)
	assertDevelopmentAdmission(t, f.build(t, f.nested, "-buildvcs=true", true), f.first)
}

func TestDevelopmentBuild_OrdinaryCheckoutProvenance(t *testing.T) {
	f := newDevelopmentBuildFixture(t)
	assertDevelopmentAdmission(t, f.build(t, f.main, "", false), f.second)
	clone := filepath.Join(f.base, "clone")
	f.run(t, f.base, nil, "git", "clone", "--quiet", "--no-local", f.main, clone)
	assertDevelopmentAdmission(t, f.build(t, clone, "", false), f.second)
}

func TestDevelopmentBuild_LinkedWorktreeDirtyRefused(t *testing.T) {
	f := newDevelopmentBuildFixture(t)
	f.write(t, f.nested, "go.mod", f.read(t, filepath.Join(f.nested, "go.mod"))+"\n// tracked dirty input\n")
	if status := f.run(t, f.main, nil, "git", "status", "--porcelain"); status != "" {
		t.Fatalf("parent must remain clean: %s", status)
	}
	probe := f.build(t, f.nested, "", true)
	if probe.Freshness != "unverifiable" || probe.Reason != "dirty_build" || !probe.Modified || probe.Called || !probe.Result.IsError {
		t.Fatalf("dirty linked build must refuse before handler: %+v", probe)
	}
}

func TestDevelopmentBuild_LinkedWorktreeSourceMismatchRefused(t *testing.T) {
	f := newDevelopmentBuildFixture(t)
	assertDevelopmentAdmission(t, f.build(t, f.nested, "", true), f.first)
	f.run(t, f.nested, nil, "git", "-c", "core.hooksPath=/dev/null", "commit", "--allow-empty", "-qm", "advance linked HEAD")
	next := f.run(t, f.nested, nil, "git", "rev-parse", "HEAD")
	if next == f.first {
		t.Fatal("real linked commit did not advance HEAD")
	}
	var probe developmentProbe
	if err := json.Unmarshal([]byte(f.probe(t, f.nested)), &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Freshness != "stale" || probe.Reason != "source_revision_mismatch" || probe.Revision != f.first || probe.Source != next || probe.Called || !probe.Result.IsError {
		t.Fatalf("advanced linked HEAD must refuse before handler: %+v", probe)
	}
}

// Mutations are applied exclusively to the disposable fixture, never this checkout.
func developmentFixtureMutation(t *testing.T, recipe, provenance string) (string, string) {
	t.Helper()
	mode := os.Getenv("WEFT_TEST_BUILD_MUTATION")
	oldRecipe, oldProvenance := recipe, provenance
	switch mode {
	case "":
	case "original-recipe":
		recipe = strings.Replace(recipe, `sh internal/scripts/development-go-build "$(CURDIR)" -ldflags "-X wefthq.dev/weft/internal/cli.Version`, `go build -ldflags "-X wefthq.dev/weft/internal/cli.Version`, 1)
	case "ordinary-policy":
		recipe = strings.ReplaceAll(recipe, `sh internal/scripts/development-go-build "$(CURDIR)"`, `go build -buildvcs=false`)
	case "dirty-predicate":
		provenance = strings.Replace(provenance, "if p.modified {", "if false && p.modified {", 1)
	case "mismatch-predicate":
		provenance = strings.Replace(provenance, "if buildRevision != sourceRevision {", "if false && buildRevision != sourceRevision {", 1)
	default:
		t.Fatalf("unknown fixture mutation: %s", mode)
	}
	if mode != "" && recipe == oldRecipe && provenance == oldProvenance {
		t.Fatalf("mutation %s did not apply", mode)
	}
	t.Logf("fixture mutation=%q applied=%t", mode, recipe != oldRecipe || provenance != oldProvenance)
	return recipe, provenance
}
