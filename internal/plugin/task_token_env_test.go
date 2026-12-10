package plugin

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestTaskTokenEnvironment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const token = "synthetic-task-token-123"
	t.Setenv("WEFT_TASK_TOKEN", token)
	for _, mode := range []string{"enforce", "observe"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("WEFT_PLUGIN_ENV_MODE", mode)
			got, err := AttachPluginEnvironment([]DiscoveredPlugin{{Manifest: &Manifest{ConsumesCredentials: true}}, {Manifest: &Manifest{}}}, "", t.TempDir(), coreplugin.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			if got[0].Env["WEFT_TASK_TOKEN"] != token {
				t.Fatal("consumer did not receive task token")
			}
			if _, ok := got[1].Env["WEFT_TASK_TOKEN"]; ok || !containsString(got[1].BlockedEnv, "WEFT_TASK_TOKEN") {
				t.Fatal("nonconsumer not protected")
			}
		})
	}
	if !strings.Contains(redactSecretValues(newSecretValueRedactor(os.Environ()), "error "+token), secretRedactionMarker) {
		t.Fatal("task token not redacted")
	}
	for _, token := range []string{"", `synthetic"token`, `synthetic\token`} {
		t.Setenv("WEFT_TASK_TOKEN", token)
		_, err := AttachPluginEnvironment(nil, "", t.TempDir(), coreplugin.ConfigSnapshot{})
		var pe *coreplugin.ProtocolError
		if !errors.As(err, &pe) || pe.ErrorKind() != "invalid_task_token" {
			t.Fatalf("expected typed invalid token refusal: %v", err)
		}
	}
}

func TestTaskTokenRestartSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const token = "synthetic-task-token-123"
	t.Setenv("WEFT_TASK_TOKEN", token)
	binary, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	if PluginEnvAllowlistSet["WEFT_TASK_TOKEN"] || containsString(NeutralEnvKeys, "WEFT_TASK_TOKEN") {
		t.Fatal("task credential became ambient or neutral")
	}
	for _, consume := range []bool{false, true} {
		env := BuildPluginEnvironment(t.TempDir(), "", "", map[string]string{"WEFT_TASK_TOKEN": token}, CredentialEnvKeys(), &Manifest{ConsumesCredentials: consume})
		transport := NewRecoverableTransport(binary, DefaultRecoveryConfig())
		env.ApplyToTransport(transport)
		for attempt := 0; attempt < 2; attempt++ {
			if err := transport.start(); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, entry := range transport.transport.cmd.Env {
				if entry == "WEFT_TASK_TOKEN="+token {
					found = true
				}
			}
			if err := transport.Close(); err != nil {
				t.Fatal(err)
			}
			if found != consume {
				t.Fatalf("restart %d: declaration-gated task snapshot lost", attempt)
			}
		}
	}
}
