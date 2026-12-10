package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWorkspacePolicyMembership(t *testing.T) {
	for _, policy := range []WorkspacePolicy{WorkspacePolicyShared, WorkspacePolicyWorktree, WorkspacePolicyDedicated} {
		t.Run(string(policy), func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.WorkspacePolicy = policy
			cfg.MaxConcurrent = 1
			cfg.Executors = []ExecutorDefinition{{Name: "claude", Adapter: "claude", MaxConcurrent: 1}}
			if err := cfg.Validate(); err != nil {
				t.Errorf("supported policy refused: %v", err)
			}
		})
	}
	for _, policy := range []WorkspacePolicy{"unknown", "Shared", " worktree ", ""} {
		t.Run("invalid-"+string(policy), func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.WorkspacePolicy = policy
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("unsupported workspace policy %q accepted", policy)
			}
			for _, want := range []string{fmt.Sprintf("%q", policy), string(WorkspacePolicyShared), string(WorkspacePolicyWorktree), string(WorkspacePolicyDedicated)} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("workspace policy error missing %q: %v", want, err)
				}
			}
		})
	}
}

func TestWorkspacePolicyYAMLDefaulting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := DefaultConfig()
	base.MaxConcurrent = 1
	base.Executors[0].MaxConcurrent = 1
	data, err := yaml.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, field, policy string
		invalid             bool
	}{
		{"shared", "workspace_policy: shared\n", WorkspacePolicyShared, false},
		{"worktree", "workspace_policy: worktree\n", WorkspacePolicyWorktree, false},
		{"dedicated", "workspace_policy: dedicated\n", WorkspacePolicyDedicated, false},
		{"omitted", "", WorkspacePolicyShared, false},
		{"typo", "workspace_policy: dedicate\n", "dedicate", true},
		{"empty", "workspace_policy: ''\n", "", true},
		{"null", "workspace_policy: null\n", "", true},
		{"number", "workspace_policy: 12\n", "12", true},
		{"case", "workspace_policy: Shared\n", "Shared", true},
		{"whitespace", "workspace_policy: ' worktree '\n", " worktree ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := strings.Replace(string(data), "workspace_policy: shared\n", tc.field, 1)
			root := t.TempDir()
			path := writeDaemonFixture(t, root, content)
			for _, entry := range []string{"LoadConfig", "LoadConfigFile", "Validate"} {
				t.Run(entry, func(t *testing.T) {
					var cfg *Config
					var err error
					switch entry {
					case "LoadConfig":
						cfg, err = LoadConfig(root)
					case "LoadConfigFile":
						cfg, err = LoadConfigFile(path, io.Discard)
					default:
						copy := *base
						copy.WorkspacePolicy = tc.policy
						cfg, err = &copy, copy.Validate()
					}
					if tc.invalid {
						if err == nil {
							t.Fatalf("invalid workspace_policy %q accepted", tc.policy)
						}
						if tc.name == "typo" {
							for _, want := range []string{`"dedicate"`, `"shared"`, `"worktree"`, `"dedicated"`} {
								if !strings.Contains(err.Error(), want) {
									t.Errorf("refusal missing %s: %v", want, err)
								}
							}
						}
						if entry != "Validate" && (cfg != nil || !strings.Contains(err.Error(), path)) {
							t.Fatalf("loader refusal lost path or returned config: %v, %v", cfg, err)
						}
						return
					}
					if err != nil || cfg.WorkspacePolicy != tc.policy {
						t.Fatalf("policy = %v, error = %v; want %q", cfg, err, tc.policy)
					}
					if err := cfg.Validate(); err != nil {
						t.Fatal(err)
					}
				})
			}
			unchanged, err := os.ReadFile(filepath.Clean(path))
			if err != nil || string(unchanged) != content {
				t.Fatalf("load changed configuration: %v", err)
			}
		})
	}
	t.Run("absent-file", func(t *testing.T) {
		cfg, err := LoadConfig(t.TempDir())
		if err != nil || cfg.WorkspacePolicy != WorkspacePolicyShared {
			t.Fatalf("absent-file default: %v, %v", cfg, err)
		}
	})
}
