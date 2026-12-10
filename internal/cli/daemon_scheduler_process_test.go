//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/spf13/cobra"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Ready-file access is confined to the parent test's temporary directory.
func writeSchedulerProcessFile(path, name string, data []byte, beforeWrite ...func()) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
		// #nosec G703 -- CreateTemp returned this path in the parent test's private directory.
		_ = os.Remove(file.Name())
	}()
	if len(beforeWrite) > 0 && beforeWrite[0] != nil {
		beforeWrite[0]()
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	// #nosec G703 -- Both paths use the parent test's private directory; name is a fixed evidence basename.
	return os.Rename(file.Name(), filepath.Join(dir, name))
}

func statSchedulerProcessFile(path, name string) (os.FileInfo, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Stat(name)
}

func schedulerProcessCommand() (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.Command(self, "-test.run=^TestSchedulerProcessHelper$"), nil
}

// This is a real scheduler-command subprocess. Its injected runner holds the
// foreground session without launching an operator's configured AI executor.
func TestSchedulerProcessHelper(t *testing.T) {
	mode := os.Getenv("C3B_SCHEDULER_PROCESS")
	if mode == "" {
		return
	}
	if mode == "executor" {
		if err := writeSchedulerProcessFile(os.Getenv("C3B_EXECUTOR_READY"), "ready.executor", []byte(strconv.Itoa(os.Getpid()))); err != nil {
			t.Fatal(err)
		}
		<-time.After(45 * time.Second)
		return
	}
	root, ready := os.Getenv("C3B_SCHEDULER_ROOT"), os.Getenv("C3B_SCHEDULER_READY")
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	DaemonRunner = func(ctx context.Context, cfg *daemon.Config, _ string, inputs runtimepath.Inputs) error {
		if mode == "claim" || mode == "recover" {
			return runRecoverySchedulerHelper(ctx, cfg, root, ready, mode)
		}
		if mode == "with-executor" {
			child, err := schedulerProcessCommand()
			if err != nil {
				return err
			}
			child.Env = append(os.Environ(), "C3B_SCHEDULER_PROCESS=executor", "C3B_EXECUTOR_READY="+ready+".executor")
			if err := child.Start(); err != nil {
				return err
			}
			// Intentionally not killed by the host; the parent test owns cleanup and
			// proves it remains alive after the scheduler host has been killed.
			deadline := time.NewTimer(10 * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for {
				if _, err := statSchedulerProcessFile(ready, "ready.executor"); err == nil {
					break
				}
				select {
				case <-deadline.C:
					return errors.New("executor child failed to exec")
				case <-tick.C:
				}
			}
		}
		if err := writeSchedulerProcessFile(ready, "ready", []byte(strconv.Itoa(os.Getpid()))); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
	command := newTestSchedulerStartCmd()
	command.SetContext(context.Background())
	err := command.Execute()
	if err != nil {
		var held *SchedulerAlreadyRunningError
		if !errors.As(err, &held) {
			t.Fatal(err)
		}
		data, marshalErr := json.Marshal(held)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if err = writeSchedulerProcessFile(ready, "ready.refused", data); err != nil {
			t.Fatal(err)
		}
	}
}

func schedulerCreateEntity(ctx context.Context, router *plugin.ComponentRouter, entity string, body map[string]any) (string, error) {
	raw, err := storageclient.New(router).Send(ctx, "create", map[string]any{"entity": entity, "body": body})
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err = json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", fmt.Errorf("missing created %s id: %s", entity, raw)
	}
	return out.ID, nil
}

func runRecoverySchedulerHelper(ctx context.Context, cfg *daemon.Config, root, ready, mode string) (err error) {
	prepared := ctx.Value(preparedSchedulerKey{}).(*preparedSchedulerRuntime)
	if mode == "claim" {
		proj, err := schedulerCreateEntity(ctx, prepared.router, "projects", map[string]any{"name": "stranded scheduler"})
		if err != nil {
			return err
		}
		rel, err := schedulerCreateEntity(ctx, prepared.router, "releases", map[string]any{"project_id": proj, "name": "active", "status": "in_progress"})
		if err != nil {
			return err
		}
		command := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
		if err := pluginproxy.Register(command, app.SelectActiveBundleTools(prepared.manager)); err != nil {
			return err
		}
		defer pluginproxy.Reset(command)
		command.SetArgs([]string{
			"tasks", "create", "--project-id", proj, "--release-id", rel,
			"--name", "stranded",
			"--acceptance-criteria", "private scheduler fixture", "--estimated-hours", "1",
			"--release-addition-approved-by", "scheduler recovery fixture",
			"--release-addition-reason", "seed the active-release task used to exercise recovery ownership",
		})
		if err := command.ExecuteContext(ctx); err != nil {
			return err
		}
	}
	registry, err := buildWorkerRegistry(cfg, root, coreexecutor.VerbosityDefault)
	if err != nil {
		return err
	}
	resolved, err := config.Resolve(root)
	if err != nil {
		return err
	}
	disabled, err := plugin.ResolveDisabledSet(root, resolved.Config)
	if err != nil {
		return err
	}
	provider, providerErr := plugin.DiscoverBundledProcessProviderExcluding(root, disabled)
	bindings, err := app.ResolveDaemonBindings(root, registry, mcp.DispatchDeps{}, nil, nil, prepared.router, provider, providerErr, runtimepath.Capture())
	if err != nil {
		return err
	}
	if closer, ok := bindings.LocalSubscriber.(interface{ Close() error }); ok {
		defer func() { err = errors.Join(err, closer.Close()) }()
	}
	service := mcp.NewDaemonToolWithDeps(registry, bindings.Deps).ForegroundDispatchService(nil)
	backend := newPluginSchedulerBackend(prepared.router)
	producer, err := daemon.NewProducer(*cfg, daemon.ProducerDeps{Service: service, Backend: backend, Scope: backend})
	if err != nil {
		return err
	}
	if err = producer.Pass(ctx); err != nil {
		return err
	}
	if err = writeSchedulerProcessFile(ready, "ready", []byte(strconv.Itoa(os.Getpid()))); err != nil {
		return err
	}
	return producer.Run(ctx)
}

// Pause the writer at the create/write boundary and apply the same Stat then
// parse sequence as waitReady's callers, without relying on process scheduling.
func TestSchedulerProcessEvidencePublication(t *testing.T) {
	for _, name := range []string{"ready.refused", "ready.executor", "ready"} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replace=%t", name, replace), func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, name)
				payload := []byte("456")
				if name == "ready.refused" {
					payload = []byte(`{"pid_file":"/pid","lock_path":"/lock"}`)
				}
				previous := []byte("123")
				if name == "ready.refused" {
					previous = []byte(`{"pid_file":"/old-pid","lock_path":"/old-lock"}`)
				}
				if replace {
					if err := os.WriteFile(path, previous, 0600); err != nil {
						t.Fatal(err)
					}
				}
				err := writeSchedulerProcessFile(path, name, payload, func() {
					if _, err := os.Stat(path); os.IsNotExist(err) {
						return
					} else if err != nil {
						t.Fatal(err)
					}
					observed, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if name == "ready.refused" {
						var held SchedulerAlreadyRunningError
						if err := json.Unmarshal(observed, &held); err != nil {
							t.Errorf("ready.refused reader saw incomplete JSON: %v", err)
						}
					} else if _, err := strconv.Atoi(string(observed)); err != nil {
						t.Errorf("%s reader saw incomplete identity: %v", name, err)
					}
					if string(observed) != string(payload) && (!replace || string(observed) != string(previous)) {
						t.Errorf("reader saw partial publication: %q", observed)
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				final, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if string(final) != string(payload) {
					t.Fatalf("published %q, want %q", final, payload)
				}
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 1 {
					t.Fatalf("publication left temporary files: %v", entries)
				}
			})
		}
	}
}
