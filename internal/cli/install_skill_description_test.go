package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestInstallSkillDescriptionsFromSourceFrontmatter(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	buf, home, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cache"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg"))
	project := t.TempDir()
	for _, dir := range []string{".git", ".weft"} {
		if err := os.Mkdir(filepath.Join(project, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(project)
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "user"); err != nil {
		t.Fatal(err)
	}
	manifests, err := filepath.Glob(filepath.Join(repo, "plugins", "*", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, manifest := range manifests {
		data, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Name   string `yaml:"name"`
			Bundle struct {
				Skills []struct {
					ID, Path  string
					InstallAs string `yaml:"install_as"`
				} `yaml:"skills"`
			} `yaml:"bundle"`
		}
		if err := yaml.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		for _, s := range m.Bundle.Skills {
			count++
			t.Run(m.Name+"/"+s.ID, func(t *testing.T) {
				source, err := os.ReadFile(filepath.Join(filepath.Dir(manifest), s.Path))
				if err != nil {
					t.Fatal(err)
				}
				want := independentSkillDescription(t, source)
				stem := s.InstallAs
				if stem == "" {
					stem = s.ID
				}
				installed, err := os.ReadFile(filepath.Join(home, ".claude", "skills", stem, "SKILL.md"))
				if err != nil {
					t.Fatal(err)
				}
				got := independentSkillDescription(t, installed)
				end := bytes.Index(source[4:], []byte("\n---\n"))
				if end < 0 {
					t.Fatal("source closing frontmatter missing")
				}
				body := append(bytes.Trim(source[4+end+5:], "\r\n"), '\n')
				if !bytes.HasSuffix(installed, body) {
					t.Error("installed body differs from source")
				}
				if !bytes.Contains(installed, []byte("<!-- weft-managed:")) {
					t.Error("missing managed provenance")
				}

				if got != strings.Join(strings.Fields(want), " ") {
					t.Errorf("installed description=%q source=%q", got, want)
				}
				if s.ID == "coordinator-task-discipline" {
					for _, phrase := range []string{"\"go\"", "\"go for it\"", "\"do it\"", "\"burn it down\"", "\"proceed\"", "\"yes please\""} {
						if !strings.Contains(got, phrase) {
							t.Errorf("installed description lacks %s", phrase)
						}
					}
				}
			})
		}
	}
	if count == 0 {
		t.Fatal("no source skills checked")
	}
	buf.Reset()
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "user"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "claude-code assets: no changes") {
		t.Fatalf("reinstall: %s", buf.String())
	}
	for _, name := range []string{"weft-sdlc-workflow", "doc-currency"} {
		t.Run(name+"/OneFrontmatterBlock", func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(home, ".claude", "skills", name, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			assertOneSkillFrontmatter(t, data)
		})
	}
}

func independentSkillDescription(t *testing.T, data []byte) string {
	t.Helper()
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) < 3 || lines[0] != "---" {
		t.Fatal("source/installed skill lacks opening frontmatter")
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] != "---" {
			continue
		}
		var fm struct {
			Description string `yaml:"description"`
		}
		if err := yaml.Unmarshal([]byte(strings.Join(lines[1:i], "\n")+"\n"), &fm); err != nil {
			t.Fatal(err)
		}
		if fm.Description == "" {
			t.Fatal("frontmatter lacks description")
		}
		return fm.Description
	}
	t.Fatal("unterminated frontmatter")
	return ""
}

func assertOneSkillFrontmatter(t *testing.T, data []byte) {
	t.Helper()
	if !bytes.HasPrefix(data, []byte("---\n")) || bytes.Count(data, []byte("\n---\n")) != 1 || bytes.Count(data, []byte("\nname: ")) != 1 {
		t.Fatalf("expected exactly one frontmatter block: %s", data)
	}
}
