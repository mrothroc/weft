package agentcorrectness

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func acAbsent(t *testing.T, label string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s: %s stat=%v", label, path, err)
		}
	}
}
func acStoreSelection(t *testing.T, f acFixture) {
	canonical := f.db
	typo := canonical + "b"
	f.db = typo
	m := acStartMCP(t, f)
	m.discovery(t)
	acAbsent(t, "AC6 typo DB materialized at boot", typo, typo+"-wal", typo+"-shm", canonical)
	for i := 0; i < 2; i++ {
		message := fmt.Sprintf("store %q does not exist; the canonical store is %q. Check --db or WEFT_DB; if this directory is uninitialized, run weft init", typo, canonical)
		m.refusal(t, "AC6 typo read did not return STORE_READ_REFUSED", "projects", map[string]any{"action": "list"}, "STORE_READ_REFUSED", message)
		acAbsent(t, "AC6 typo DB materialized after read", typo, typo+"-wal", typo+"-shm", canonical)
	}
	m.capturePlugin(t)
	m.process.finish(t)
	acAbsent(t, "AC6 typo DB materialized after teardown", typo, typo+"-wal", typo+"-shm", canonical)
	f.db = canonical
	m = acStartMCP(t, f)
	r := m.agentCall(t, "projects", map[string]any{"action": "list"})
	object, ok := r.value.(map[string]any)
	rows, rowsOK := object["items"].([]any)
	if r.bad || !ok || !rowsOK || len(rows) != 0 {
		t.Fatalf("canonical empty read: %v", r)
	}
	acAbsent(t, "AC6 canonical read materialized store", canonical, canonical+"-wal", canonical+"-shm")
	id := acField(t, m.success(t, "projects", map[string]any{"action": "create", "name": "canonical first write"}), "id")
	info, err := os.Stat(canonical)
	if err != nil || info.Size() == 0 {
		t.Fatalf("canonical first write: %v %v", info, err)
	}
	r = m.agentCall(t, "projects", map[string]any{"action": "list"})
	object, ok = r.value.(map[string]any)
	rows, rowsOK = object["items"].([]any)
	if r.bad || !ok || !rowsOK || len(rows) != 1 || rows[0].(map[string]any)["id"] != id {
		t.Fatalf("canonical project readback: %v", r)
	}
	m.capturePlugin(t)
	m.process.finish(t)
}

type acSkill struct{ plugin, id, stem, source string }

func acSourceSkills(t *testing.T, repo string) []acSkill {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(repo, "plugins", "*", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var skills []acSkill
	seen := map[string]bool{}
	for _, path := range paths {
		// #nosec G703 -- read-only manifest glob under the operator-selected absolute source tree, never MCP input.
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Name   string `yaml:"name"`
			Bundle struct {
				Skills []struct {
					ID, Path  string
					InstallAs string `yaml:"install_as"`
				} `yaml:"skills"`
			} `yaml:"bundle"`
		}
		if err := yaml.Unmarshal(data, &manifest); err != nil {
			t.Fatal(err)
		}
		for _, s := range manifest.Bundle.Skills {
			stem := s.InstallAs
			if stem == "" {
				stem = s.ID
			}
			if seen[stem] {
				t.Fatalf("duplicate managed skill %s", stem)
			}
			seen[stem] = true
			skills = append(skills, acSkill{manifest.Name, s.ID, stem, filepath.Join(filepath.Dir(path), s.Path)})
		}
	}
	if err := acSkillCoverageError(repo, skills); err != nil {
		t.Fatal(err)
	}
	return skills
}

func acSkillCoverageError(repo string, skills []acSkill) error {
	// Every Markdown source under plugins/*/skills belongs to the managed skill
	// layout. Enumerate it independently of manifests, recursively, with no
	// exclusions; docs and examples outside that layout are separate assets.
	dirs, err := filepath.Glob(filepath.Join(repo, "plugins", "*", "skills"))
	if err != nil {
		return err
	}
	disk := map[string]bool{}
	for _, dir := range dirs {
		// #nosec G703 -- read-only walk under the operator-selected absolute source tree, never MCP input.
		if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || filepath.Ext(path) != ".md" {
				return nil
			}
			rel, err := filepath.Rel(repo, path)
			if err != nil {
				return err
			}
			disk[filepath.ToSlash(rel)] = true
			return nil
		}); err != nil {
			return fmt.Errorf("enumerate skill sources in %s: %w", dir, err)
		}
	}
	declared := map[string]bool{}
	for _, skill := range skills {
		rel, err := filepath.Rel(repo, skill.source)
		if err != nil {
			return err
		}
		declared[filepath.ToSlash(rel)] = true
	}
	var missing, extra []string
	for path := range disk {
		if !declared[path] {
			missing = append(missing, path)
		}
	}
	for path := range declared {
		if !disk[path] {
			extra = append(extra, path)
		}
	}
	if len(missing) != 0 || len(extra) != 0 {
		sort.Strings(missing)
		sort.Strings(extra)
		return fmt.Errorf("AC7 source skill path coverage mismatch: missing=%v extra=%v", missing, extra)
	}
	if len(skills) == 0 {
		return fmt.Errorf("AC7 no source skills checked")
	}
	return nil
}

func acSkillFrontmatterError(installed, body []byte) error {
	if !bytes.HasSuffix(installed, body) {
		return fmt.Errorf("cannot isolate frontmatter from source body suffix")
	}
	// The source body fixes the end of the installed metadata header. Only that
	// region may contain frontmatter; body horizontal rules are never counted.
	// A second frontmatter block before the unchanged body is still rejected.
	header := installed[:len(installed)-len(body)]
	lines := bytes.Split(bytes.ReplaceAll(header, []byte("\r\n"), []byte("\n")), []byte("\n"))
	if len(lines) == 0 || !bytes.Equal(lines[0], []byte("---")) {
		return fmt.Errorf("frontmatter opening missing")
	}
	delimiters := 0
	for _, line := range lines {
		if bytes.Equal(line, []byte("---")) {
			delimiters++
		}
	}
	if delimiters != 2 {
		return fmt.Errorf("expected one frontmatter block in metadata header, found %d delimiter lines", delimiters)
	}
	return nil
}
func acFrontmatter(t *testing.T, data []byte) (string, []byte) {
	t.Helper()
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) < 3 || string(lines[0]) != "---" {
		t.Fatal("skill frontmatter opening missing")
	}
	for i := 1; i < len(lines); i++ {
		if string(lines[i]) != "---" {
			continue
		}
		var fm struct {
			Description string `yaml:"description"`
		}
		if err := yaml.Unmarshal(bytes.Join(lines[1:i], []byte("\n")), &fm); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(fm.Description) == "" {
			t.Fatal("skill source description absent")
		}
		body := append(bytes.Trim(bytes.Join(lines[i+1:], []byte("\n")), "\r\n"), '\n')
		return fm.Description, body
	}
	t.Fatal("skill closing frontmatter missing")
	return "", nil
}
func acInstalledSkills(t *testing.T, f acFixture, repo string) {
	roster := acSourceSkills(t, repo)
	f.cli(t, "install", "--client", "claude-code", "--scope", "user")
	indexBytes, err := os.ReadFile(filepath.Join(f.home, ".claude", ".weft-managed-index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		Entries []struct {
			Path   string `json:"path"`
			Kind   string `json:"asset_type"`
			Plugin string `json:"source_plugin"`
			ID     string `json:"source_id"`
		} `json:"entries"`
	}
	acDecode(t, indexBytes, &index)
	actual := map[string]string{}
	for _, entry := range index.Entries {
		if entry.Kind == "skill" {
			key := entry.Plugin + "/" + entry.ID
			if _, exists := actual[key]; exists {
				t.Errorf("duplicate managed index skill %s", key)
			}
			actual[key] = entry.Path
		}
	}
	expected := map[string]string{}
	before := map[string][]byte{}
	for _, skill := range roster {
		key := skill.plugin + "/" + skill.id
		path := filepath.Join(f.home, ".claude", "skills", skill.stem, "SKILL.md")
		expected[key] = path
		t.Run(key, func(t *testing.T) {
			source, err := os.ReadFile(skill.source)
			if err != nil {
				t.Fatal(err)
			}
			want, body := acFrontmatter(t, source)
			installed, err := os.ReadFile(path)
			if err != nil {
				t.Errorf("AC7 missing installed managed skill: %s: %v", key, err)
				return
			}
			before[key] = installed
			got, _ := acFrontmatter(t, installed)
			if got != strings.Join(strings.Fields(want), " ") {
				t.Errorf("AC7 installed description differs from source: %s: installed=%q source=%q", key, got, want)
			}
			if !bytes.HasSuffix(installed, body) {
				t.Errorf("AC7 managed skill body suffix differs: %s", key)
			}
			if !bytes.Contains(installed, []byte("<!-- weft-managed:")) {
				t.Errorf("AC7 managed skill provenance marker missing: %s", key)
			}
			if err := acSkillFrontmatterError(installed, body); err != nil {
				t.Errorf("AC7 managed skill frontmatter structure: %s: %v", key, err)
			}
			if actual[key] != path {
				t.Errorf("AC7 missing installed managed skill: %s: index path=%q", key, actual[key])
			}
		})
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("AC7 managed skill roster mismatch: installed=%d expected=%d", len(actual), len(expected))
	}
	out := f.cli(t, "install", "--client", "claude-code", "--scope", "user")
	if !strings.Contains(out, "claude-code assets: no changes") {
		t.Errorf("skill install idempotence: %s", out)
	}
	for _, s := range roster {
		key := s.plugin + "/" + s.id
		if before[key] == nil {
			continue
		}
		after, err := os.ReadFile(expected[key])
		if err != nil || !bytes.Equal(after, before[key]) {
			t.Errorf("reinstall changed %s: %v", key, err)
		}
	}
}

// TestSkillAssetChecks exercises asset guards without starting a fixture server.
func TestSkillAssetChecks(t *testing.T) {
	t.Run("source_path_coverage", func(t *testing.T) {
		repo := t.TempDir()
		first := filepath.Join(repo, "plugins", "alpha", "skills", "one.md")
		second := filepath.Join(repo, "plugins", "beta", "skills", "nested", "two.md")
		for _, path := range []string{first, second} {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("skill source\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cases := []struct {
			name           string
			roster         []acSkill
			missing, extra string
		}{
			{name: "complete", roster: []acSkill{{source: first}, {source: second}}},
			{name: "dropped_plugin", roster: []acSkill{{source: first}}, missing: "plugins/beta/skills/nested/two.md"},
			{name: "missing_and_extra", roster: []acSkill{{source: first}, {source: filepath.Join(repo, "plugins", "alpha", "docs", "not-a-skill.md")}}, missing: "plugins/beta/skills/nested/two.md", extra: "plugins/alpha/docs/not-a-skill.md"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				err := acSkillCoverageError(repo, c.roster)
				if c.missing == "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil {
					t.Fatalf("source roster silently omitted %s", c.missing)
				}
				if !strings.Contains(err.Error(), "missing=["+c.missing+"]") {
					t.Errorf("missing source path diagnostic: %v", err)
				}
				if c.extra != "" && !strings.Contains(err.Error(), "extra=["+c.extra+"]") {
					t.Errorf("extra source path diagnostic: %v", err)
				}
			})
		}
	})
	t.Run("frontmatter_structure", func(t *testing.T) {
		header := []byte("---\nname: example\ndescription: source description\n---\n")
		marker := []byte("<!-- weft-managed: example -->\n")
		for _, c := range []struct {
			name    string
			body    []byte
			doubled bool
		}{
			{name: "ordinary_body", body: []byte("# Skill\n\nBody.\n")},
			{name: "body_horizontal_rule", body: []byte("# Skill\n\n---\n\nBody.\n")},
			{name: "doubled_frontmatter", body: []byte("# Skill\n\nBody.\n"), doubled: true},
		} {
			t.Run(c.name, func(t *testing.T) {
				installed := append([]byte{}, header...)
				if c.doubled {
					installed = append(installed, header...)
				}
				installed = append(installed, marker...)
				installed = append(installed, c.body...)
				err := acSkillFrontmatterError(installed, c.body)
				if c.doubled {
					if err == nil {
						t.Fatal("doubled frontmatter accepted")
					}
					return
				}
				if err != nil {
					t.Fatalf("valid body rejected as frontmatter: %v", err)
				}
			})
		}
	})
}
