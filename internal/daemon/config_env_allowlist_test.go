package daemon

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestExecutorEnvAllowlistFromConfig(t *testing.T) {
	const prefix = "executors:\n  - name: fixture\n    adapter: pi\n    max_concurrent: 1\n"
	for _, tc := range []struct {
		name string
		list string
		want []string
	}{
		{"omitted", "", nil},
		{"empty", "    env_allowlist: []\n", []string{}},
		{"replacement", "    env_allowlist: [PATH, FIXTURE_PROVIDER_KEY]\n", []string{"PATH", "FIXTURE_PROVIDER_KEY"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadConfigFile(writeDaemonFixture(t, t.TempDir(), prefix+tc.list), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			assertExecutorEnvAllowlist(t, cfg, tc.want)
		})
	}
	for _, invalid := range []string{
		"null", "[null]", "[false]", "[123]", "{PATH: true}", "[PATH, PATH]", "[\"LC_*\"]",
		"[\"NAME=value\"]", "[WEFT_API_TOKEN]", "[WEFT_NEW_ROUTING]", "[GIT_CONFIG_KEY_9]", "[GIT_DIR]", "[SSH_AUTH_SOCK]",
	} {
		t.Run(invalid, func(t *testing.T) {
			_, err := LoadConfigFile(writeDaemonFixture(t, t.TempDir(), prefix+"    env_allowlist: "+invalid+"\n"), io.Discard)
			if err == nil || !strings.Contains(err.Error(), "env_allowlist") {
				t.Fatalf("expected env_allowlist validation for %s, got %v", invalid, err)
			}
		})
	}
	t.Run("global-json", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		file := filepath.Join(home, ".weft", "config.json")
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		project := t.TempDir()
		writeGlobal := func(field string) {
			t.Helper()
			data := `{"daemon.executors":[{"name":"fixture","adapter":"pi","max_concurrent":1` + field + `}]}`
			if err := os.WriteFile(file, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct {
			field string
			want  []string
		}{
			{"", nil},
			{`,"env_allowlist":[]`, []string{}},
			{`,"env_allowlist":["PATH","FIXTURE_PROVIDER_KEY"]`, []string{"PATH", "FIXTURE_PROVIDER_KEY"}},
		} {
			writeGlobal(tc.field)
			cfg, err := LoadConfig(project)
			if err != nil {
				t.Fatal(err)
			}
			assertExecutorEnvAllowlist(t, cfg, tc.want)
		}
		for _, invalid := range []string{"null", "[null]", "[true]", `["WEFT_TASK_TOKEN"]`, `["PATH","PATH"]`} {
			writeGlobal(`,"env_allowlist":` + invalid)
			if _, err := LoadConfig(project); err == nil || !strings.Contains(err.Error(), "env_allowlist") {
				t.Errorf("expected global validation for %s, got %v", invalid, err)
			}
		}
	})
}

func TestEnableExecutorDefinitionPreservesEmptyEnvAllowlist(t *testing.T) {
	path := writeDaemonFixture(t, t.TempDir(), "enabled_executors: [pi]\n")
	def := ExecutorDefinition{Name: "fixture", Adapter: "pi", MaxConcurrent: 1}
	empty := []string{}
	def.EnvAllowlist = &empty
	if _, err := EnableExecutorDefinition(path, def); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Executors []struct {
			EnvAllowlist yaml.Node `yaml:"env_allowlist"`
		} `yaml:"executors"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Executors) != 1 || doc.Executors[0].EnvAllowlist.Kind != yaml.SequenceNode || len(doc.Executors[0].EnvAllowlist.Content) != 0 {
		t.Fatalf("explicit empty sequence was lost by the config writer:\n%s", data)
	}
	cfg, err := LoadConfigFile(path, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	assertExecutorEnvAllowlist(t, cfg, []string{})
}

func assertExecutorEnvAllowlist(t *testing.T, cfg *Config, want []string) {
	t.Helper()
	for _, entry := range cfg.ExecutorConfigs() {
		if entry.Name != "fixture" {
			continue
		}
		if got := entry.EnvAllowlist; !reflect.DeepEqual(got, want) {
			t.Errorf("catalogue profile = %#v, want %#v", got, want)
		}
		return
	}
	t.Fatal("fixture executor missing from catalogue")
}
