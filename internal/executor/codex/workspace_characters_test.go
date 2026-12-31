package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

func TestManagedGitRootsUnsafeCharacters(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt character bound applies on macOS")
	}
	for _, char := range []rune{'"', '\\', '\x00', '\t', '\n', '\r', '\x1b', '\x7f', '\u0085', '\u2028', '\u2029'} {
		t.Run(fmt.Sprintf("U%04X", char), func(t *testing.T) {
			home := isolatedCodexHome(t)
			common := filepath.Join(home, "common")
			facts := coreexecutor.ManagedWorkspaceGit{CommonDir: common, GitDir: filepath.Join(common, "worktrees", "unsafe"+string(char)), SourceRoot: filepath.Join(home, "source"), Branch: "refs/heads/weft/lease/fixture"}
			_, err := managedGitRoots(t.Context(), facts, home)
			var unsafe *UnsafeWritableRootError
			if !errors.As(err, &unsafe) || unsafe.Root != facts.GitDir || unsafe.Character != char || !strings.Contains(err.Error(), fmt.Sprintf("%U", char)) {
				t.Fatalf("expected unsafe writable root error naming %U, got %v", char, err)
			}
		})
	}
}

func TestManagedGitRootsUnsafeWorkspaceRoot(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt character bound applies on macOS")
	}
	home := isolatedCodexHome(t)
	common := filepath.Join(home, "common")
	facts := coreexecutor.ManagedWorkspaceGit{RootDir: filepath.Join(home, `work"tree`), CommonDir: common, GitDir: filepath.Join(common, "worktrees", "fixture"), SourceRoot: filepath.Join(home, "source"), Branch: "refs/heads/weft/lease/fixture"}
	_, err := managedGitRoots(t.Context(), facts, home)
	var unsafe *UnsafeWritableRootError
	if !errors.As(err, &unsafe) || unsafe.Root != facts.RootDir || unsafe.Character != '"' {
		t.Fatalf("expected typed workspace-root refusal, got %v", err)
	}
}

func TestCodexUnmanagedWorkspaceUnsafeRootUnchanged(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(fmt.Sprint(worker), func(t *testing.T) {
			f := managedCodexRepoWithGitName(t, isolatedCodexHome(t), `git "quoted" é`)
			copy := *f.ws
			copy.ManagedIdentity = nil
			f.ws = &copy
			binary, record := managedArgvFake(t)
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
			for _, arg := range recordedCodexArgs(t, record) {
				if strings.HasPrefix(arg, "sandbox_workspace_write.writable_roots=") {
					t.Fatalf("unmanaged invocation gained roots: %s", arg)
				}
			}
		})
	}
}

func TestCodexManagedWorkspaceUnsafeRootBeforeLaunch(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt character bound applies on macOS")
	}
	for index, name := range []string{`git "quoted" é`, `git back\slash é`} {
		for _, worker := range []bool{false, true} {
			for _, mode := range []string{"legacy", "settings", "fresh", "resume"} {
				t.Run(fmt.Sprintf("case%d/%t/%s", index, worker, mode), func(t *testing.T) {
					f := managedCodexRepoWithGitName(t, isolatedCodexHome(t), name)
					binary, record := managedArgvFake(t)
					cfg := executor.ExecutorConfig{Name: "codex", Model: "fixture-model", Sandbox: "workspace-write"}
					if mode != "legacy" {
						cfg.Invocation = &executor.InvocationSettings{}
					}
					if mode == "fresh" || mode == "resume" {
						cfg.Invocation.Session = &executor.NativeSessionRequest{Principal: "author", PortabilityScope: "fixture"}
					}
					if mode == "resume" {
						cfg.Invocation.Session.Resume = &coreexecutor.AffinitySession{Engine: "codex", AdapterVersion: nativeVersion, SessionID: "managed-native", Principal: "author", PortabilityScope: "fixture"}
					}
					factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
					if worker {
						factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
					}
					adapter, err := factory(cfg)
					if err != nil {
						t.Fatal(err)
					}
					var unsafe *UnsafeWritableRootError
					if _, err := invokeManagedCodex(t.Context(), f, adapter, testQuest()); !errors.As(err, &unsafe) || !strings.Contains(err.Error(), "unsafe writable root") {
						t.Errorf("expected unsafe-root refusal before launch, got %v", err)
					}
					if _, err := os.Stat(record); !os.IsNotExist(err) {
						t.Errorf("process started before refusal: %v", err)
					}
				})
			}
		}
	}
}
