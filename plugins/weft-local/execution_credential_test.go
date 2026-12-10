package weftlocal

import (
	"context"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestLocalExecutionNeedsNoCredential(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_TASK_TOKEN", "")
	_ = os.Unsetenv("WEFT_TASK_TOKEN")
	raw, err := os.ReadFile("plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Consumes   bool `yaml:"consumes_credentials"`
		Components map[string]struct {
			Capabilities []struct {
				Name string `yaml:"name"`
			} `yaml:"capabilities"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Consumes {
		t.Fatal("local plugin must not require remote credentials")
	}
	for _, component := range manifest.Components {
		for _, cap := range component.Capabilities {
			if cap.Name == coreplugin.ExecutionCredentialCapability {
				t.Fatal("local plugin must not advertise credential issuance")
			}
		}
	}
	p := newLiveGuidancePlugin(t)
	project := liveProjectID(t, p)
	id := liveTaskID(t, p, project, "", "local executor", false)
	_ = liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "executor"})
	task, err := p.services.entity.Tasks.Get(context.Background(), id)
	if err != nil || task.ClaimedBy != "executor" {
		t.Fatalf("local claim failed: %v", err)
	}
}
