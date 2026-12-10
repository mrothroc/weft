package daemon

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"reflect"
	"strings"
	"testing"
)

func TestDaemonExecutorOptions(t *testing.T) {
	cfg, _, err := parseConfigData([]byte("executors:\n  - name: native\n    adapter: codex\n    max_concurrent: 1\n    options: {model_reasoning_effort: high}\n"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cfg.Executors[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"options":{"model_reasoning_effort":"high"}`) {
		t.Fatalf("daemon options were dropped: %s", data)
	}
}

func TestDaemonExecutorOptionsTypesAndIsolation(t *testing.T) {
	for _, options := range []string{"{effort: 7}", "{effort: null}", "null", "[]"} {
		if _, _, err := parseConfigData([]byte("executors:\n  - name: native\n    adapter: codex\n    options: " + options + "\n")); err == nil {
			t.Errorf("non-string options accepted: %s", options)
		}
	}
	cfg, _, err := parseConfigData([]byte("executors:\n  - name: native\n    adapter: codex\n    options: {model_reasoning_effort: high}\n"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := cfg.ExecutionDefaults()
	snapshot["native"].Options["model_reasoning_effort"] = "low"
	if cfg.Executors[0].Options["model_reasoning_effort"] != "high" {
		t.Fatal("snapshot shares config options")
	}
}

func TestExecutorOptionsMalformedNodesRefused(t *testing.T) {
	scalar := func(value string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value} }
	for _, node := range []*yaml.Node{
		{Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("options")}},
		{Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("options"), {Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("effort")}}}},
	} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("malformed mapping panicked: %v", p)
				}
			}()
			var definition ExecutorDefinition
			if err := definition.UnmarshalYAML(node); err == nil {
				t.Error("malformed mapping accepted")
			}
		}()
	}
}
func TestExecutorOptionsAliasesMatchYAMLDecoder(t *testing.T) {
	for _, body := range []string{
		"shared: &opts {effort: high}\nexecutors: [{name: native, options: *opts}]\n",
		"key: &key effort\nvalue: &value high\nexecutors: [{name: native, options: {*key: *value}}]\n",
		"shared: &opts {effort: high}\nexecutors: [{name: native, options: {<<: *opts}}]\n",
		"shared: &base {options: {effort: high}}\nexecutors: [{<<: *base, name: native}]\n",
	} {
		type plain ExecutorDefinition
		var expected struct {
			Executors []plain `yaml:"executors"`
		}
		if err := yaml.Unmarshal([]byte(body), &expected); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Executors []ExecutorDefinition `yaml:"executors"`
		}
		if err := yaml.Unmarshal([]byte(body), &got); err != nil {
			t.Errorf("valid alias refused: %v", err)
			continue
		}
		if !reflect.DeepEqual(got.Executors[0].Options, expected.Executors[0].Options) {
			t.Fatalf("aliases changed options: %+v", got)
		}
	}
}
