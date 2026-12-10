//go:build darwin || linux

package pi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestNamedExecutorEnvAllowlist(t *testing.T) {
	t.Setenv("FIXTURE_PROFILE_A", "value-a")
	t.Setenv("FIXTURE_PROFILE_B", "value-b")
	t.Setenv("OPENAI_API_KEY", "fixture-provider")
	dir := t.TempDir()
	binary, receipt := filepath.Join(dir, "fake-pig"), filepath.Join(dir, "environment")
	script := "#!/bin/sh\nprintf '%s|%s|%s\\n' \"${FIXTURE_PROFILE_A-}\" \"${FIXTURE_PROFILE_B-}\" \"${OPENAI_API_KEY+unexpected}\" > '" + receipt + "'\n" +
		executortest.PiStreamScript(executortest.PiSuccess("answer"))
	executortest.WriteFakeEngine(t, binary, script)
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("pi", NewAdapterFactory(func(string) (string, error) { return binary, nil }))
	first := executor.ExecutorConfig{Name: "pig-a", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}
	second := executor.ExecutorConfig{Name: "pig-b", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}
	first.EnvAllowlist = []string{"PATH", "FIXTURE_PROFILE_A"}
	second.EnvAllowlist = []string{"PATH", "FIXTURE_PROFILE_B"}
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{first, second}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"pig-a": "value-a||", "pig-b": "|value-b|"} {
		t.Run(name, func(t *testing.T) {
			adapter, err := registry.Create(name, "")
			if err != nil {
				t.Fatal(err)
			}
			runPiEnvironmentProbe(t, adapter, t.TempDir())
			got, err := os.ReadFile(receipt)
			if err != nil || strings.TrimSpace(string(got)) != want {
				t.Errorf("wrong named environment for %s: %q, read error %v", name, got, err)
			}
		})
	}
}

func TestNativeSessionEnvAllowlist(t *testing.T) {
	for name, factory := range map[string]func(executor.LookPathFunc) executor.AdapterFactory{
		"inprocess": NewAdapterFactory,
		"worker": func(lookup executor.LookPathFunc) executor.AdapterFactory {
			return NewWorkerAdapterFactory(true, coreexecutor.VerbosityQuiet, lookup)
		},
	} {
		t.Run(name, func(t *testing.T) {
			receipt := filepath.Join(t.TempDir(), "environment")
			binary, _ := nativePiFakeWithBeforeOutput(t,
				"printf '%s|%s\\n' \"${FIXTURE_PI_SESSION-}\" \"${FIXTURE_PI_AMBIENT+unexpected}\" > '"+receipt+"'\n")
			adapterFactory := factory(func(string) (string, error) { return binary, nil })
			root, workspace := physicalTemp(t), physicalTemp(t)
			t.Setenv("FIXTURE_PI_AMBIENT", "fixture-ambient")
			var prior *coreexecutor.AffinitySession
			for _, phase := range []string{"fresh", "resume"} {
				t.Run(phase, func(t *testing.T) {
					t.Setenv("FIXTURE_PI_SESSION", phase)
					cfg := executor.ExecutorConfig{Name: "pig", Model: "model-a", Invocation: &executor.InvocationSettings{Session: retainedRequest(t, root, prior)}}
					cfg.EnvAllowlist = []string{"PATH", "FIXTURE_PI_SESSION"}
					adapter, err := adapterFactory(cfg)
					if err != nil {
						t.Fatal(err)
					}
					prior = runPiEnvironmentProbe(t, adapter, workspace)
					if prior == nil {
						t.Fatal("probe did not produce a native session")
					}
					got, err := os.ReadFile(receipt)
					if err != nil || strings.TrimSpace(string(got)) != phase+"|" {
						t.Errorf("wrong native session environment: %q, read error %v", got, err)
					}
				})
				if prior == nil {
					break
				}
			}
		})
	}
}

func runPiEnvironmentProbe(t *testing.T, adapter executor.Executor, workspace string) *coreexecutor.AffinitySession {
	t.Helper()
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "item", Description: "fixture prompt"}}
	events, err := adapter.Execute(t.Context(), workspace, quest)
	if err != nil {
		t.Fatal(err)
	}
	var session *coreexecutor.AffinitySession
	complete := false
	for event := range events {
		switch event := event.(type) {
		case executor.FailedEvent:
			t.Errorf("Pi probe failed: %v", event.Err)
		case executor.NativeSessionEvent:
			session = &event.Session
		case executor.CompleteEvent:
			complete = true
		}
	}
	if !complete {
		t.Fatal("Pi probe did not complete")
	}
	return session
}
