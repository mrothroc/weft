package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func TestLaunchSafeguardsProcess(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			f := enginelaunch.NewLaunchFixture(t)
			look := func(string) (string, error) { return f.Binary, nil }
			var factory executor.AdapterFactory
			factory = NewAdapterFactory(look)
			if worker {
				factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, look)
			}
			f.Run(t, factory)
		})
	}
}

func TestManagedGrantCommitWithLaunchEnvironment(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			f := managedCodexRepo(t, isolatedCodexHome(t))
			binary, record := managedArgvFake(t)
			data, err := os.ReadFile(binary)
			if err != nil {
				t.Fatal(err)
			}
			commands := "printf 'changed\\n' > line.txt\ngit add line.txt\ngit commit -qm 'managed local control'\n"
			data = []byte(strings.Replace(string(data), "pwd >", commands+"pwd >", 1))
			destination, err := os.OpenRoot(filepath.Dir(binary))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := destination.Close(); err != nil {
					t.Error(err)
				}
			}()
			file, err := destination.OpenFile(filepath.Base(binary), os.O_WRONLY|os.O_TRUNC, 0700)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write(data); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
			if worker {
				factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
			}
			adapter, err := factory(executor.ExecutorConfig{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := invokeManagedCodex(t.Context(), f, adapter, testQuest()); err != nil {
				t.Fatal(err)
			}
			ref, err := coreexecutor.CaptureWorkspaceResult(t.Context(), f.ws, f.ws.ManagedIdentity.Lease)
			if err != nil || ref == nil {
				t.Fatalf("managed commit capture: %v", err)
			}
			args := recordedCodexArgs(t, record)
			found := false
			for _, arg := range args {
				if strings.HasPrefix(arg, "sandbox_workspace_write.writable_roots=") {
					found = true
				}
			}
			if !found {
				t.Fatal("managed Git grant missing")
			}
			if codexGit(t, f.ws.RootDir, "show", "HEAD:line.txt") != "changed" {
				t.Fatal("child commit missing")
			}
			t.Log("managed four-root grant retained; child local commit captured")
		})
	}
}

func TestLaunchSafeguardsNativeProcess(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			f := enginelaunch.NewLaunchFixture(t)
			var resume *coreexecutor.AffinitySession
			for _, turn := range []string{"fresh", "resume"} {
				t.Run(turn, func(t *testing.T) {
					cfg := sessionConfig()
					cfg.Invocation.Session.Resume = resume
					look := func(string) (string, error) { return f.Binary, nil }
					factory := NewAdapterFactory(look)
					if worker {
						factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, look)
					}
					resume = f.RunConfig(t, factory, cfg)
					if resume == nil {
						t.Fatal("native session not captured")
					}
				})
			}
		})
	}
}
