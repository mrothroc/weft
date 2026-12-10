package cli

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAuthExecInputChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_INPUT_CHILD") != "1" {
		return
	}
	_, _ = os.Stdout.WriteString(os.Getenv("WEFT_TEST_PASSTHROUGH"))
	os.Exit(0)
}

func TestAuthExecCapturedEnvironment(t *testing.T) {
	t.Setenv("WEFT_TASK_TOKEN", "")
	if err := os.Unsetenv("WEFT_TASK_TOKEN"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_TEST_INPUT_CHILD", "1")
	t.Setenv("WEFT_TEST_PASSTHROUGH", "captured")
	inputs := runtimepath.CaptureProcess()
	t.Setenv("WEFT_TEST_PASSTHROUGH", "ambient-later")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := newAuthExecCommand(func(context.Context, coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
		return coreplugin.ExecutionCredentialResponse{Version: 1, ScopeID: "scope", SubjectID: "subject", Token: executionCredentialCanary, ExpiresAt: time.Now().UTC().Add(time.Hour)}, nil
	}, inputs)
	var out bytes.Buffer
	command.SetOut(&out)
	command.SetErr(&out)
	command.SetArgs([]string{"--scope-id", "scope", "--subject-id", "subject", "--", self, "-test.run=^TestAuthExecInputChild$"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "captured" {
		t.Fatalf("child inherited another invocation: %q", out.String())
	}
}

func TestAuthExecCapturedTaskToken(t *testing.T) {
	for _, value := range []string{"", "relative", "invalid\nvalue"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(coreplugin.TaskTokenEnvKey, value)
			inputs := runtimepath.CaptureProcess()
			if err := os.Unsetenv(coreplugin.TaskTokenEnvKey); err != nil {
				t.Fatal(err)
			}
			called := false
			command := newAuthExecCommand(func(context.Context, coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
				called = true
				return coreplugin.ExecutionCredentialResponse{}, nil
			}, inputs)
			command.SetArgs([]string{"--scope-id", "scope", "--subject-id", "subject", "--", "unused"})
			if err := command.Execute(); err == nil || called != (coreplugin.ValidateTaskToken(value, "environment") == nil) {
				t.Fatalf("captured invalid token bypassed validation: called=%v err=%v", called, err)
			}
		})
	}
}
