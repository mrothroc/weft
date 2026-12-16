package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/workerlabels"
)

func TestWorkerWorkspacePolicyStartup(t *testing.T) {
	for _, policy := range []string{"", daemon.WorkspacePolicyShared, daemon.WorkspacePolicyWorktree, daemon.WorkspacePolicyDedicated} {
		for _, persistent := range []bool{false, true} {
			for _, limit := range []int{1, 2, 3} {
				t.Run(fmt.Sprintf("%s/persistent-%t/cap-%d", policy, persistent, limit), func(t *testing.T) {
					cfg := daemon.DefaultConfig()
					cfg.WorkspacePolicy = policy
					cfg.MaxConcurrent = limit
					cfg.Executors[0].MaxConcurrent = 1
					capacityLookup(t, cfg.Executors[0].Adapter)
					data, err := yaml.Marshal(cfg)
					if err != nil {
						t.Fatal(err)
					}
					if policy == "" {
						data = []byte(strings.Replace(string(data), "workspace_policy: \"\"\n", "", 1))
					}
					root := capacityProject(t, string(data))
					t.Setenv("HOME", t.TempDir())
					t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
					if persistent {
						capacityCommittedRepo(t, root)
					}
					t.Chdir(root)
					reached, stop := admissionDiscovery(t)
					cmd := admissionWorkerCmd(filepath.Join(root, ".weft", "daemon.yaml"), false)
					cmd.SetContext(t.Context())
					loaded, verbosity, err := loadWorkerStartConfig(cmd, root)
					if err == nil {
						err = runWorkerMode(cmd, loaded, root, verbosity, "policy-fixture", func() error {
							t.Error("discovery barrier must precede readiness")
							return nil
						}, runtimepath.Inputs{})
					}
					refused := policy == daemon.WorkspacePolicyWorktree && !persistent || policy == daemon.WorkspacePolicyDedicated && (!persistent || limit != 1)
					if refused {
						var refusal *WorkerWorkspaceError
						if !errors.As(err, &refusal) || *reached {
							t.Fatalf("workspace refusal must precede discovery: reached=%t err=%v", *reached, err)
						}
						want := workspaceDedicatedConcurrency
						if !persistent {
							want = workspaceDedicatedRoot
							if policy == daemon.WorkspacePolicyWorktree {
								want = workspaceWorktreeSource
							}
						}
						if refusal.Reason != want || refusal.Policy != policy || refusal.Shape != workerlabels.DeriveShape(map[string]string{"project_root": root}) || refusal.Remedy == "" || refusal.Code() != "WORKER_WORKSPACE_REFUSED" || commandExitCode(err) != 1 {
							t.Fatalf("incomplete typed refusal: %+v", refusal)
						}
						if !strings.Contains(err.Error(), refusal.Remedy) {
							t.Fatalf("startup hid remedy: %v", err)
						}
						return
					}
					if !errors.Is(err, stop) || !*reached {
						t.Fatalf("supported startup did not reach discovery: %v", err)
					}
					setup, err := prepareWorkerExecution(t.Context(), loaded, root, "policy-fixture", executor.VerbosityDefault)
					if err != nil {
						t.Fatal(err)
					}
					if setup.identity.MaxParallel != 1 {
						t.Fatalf("effective capacity must retain executor cap 1: %d", setup.identity.MaxParallel)
					}
					_, managed := setup.provisioner.(executor.LeaseWorkspaceProvisioner)
					if managed != (persistent && policy != daemon.WorkspacePolicyDedicated) {
						t.Fatalf("wrong startup provider: %T", setup.provisioner)
					}
					first := policyWorkspace(t, setup.provisioner, "first")
					second := policyWorkspace(t, setup.provisioner, "second")
					if persistent && policy == daemon.WorkspacePolicyDedicated {
						if first != root || second != root {
							t.Fatalf("dedicated must execute at project root: %q %q", first, second)
						}
					} else if first == second || first == root || second == root {
						t.Fatalf("leases must have independent roots outside source: %q %q", first, second)
					}
					if persistent && cliWorkspaceGit(t, root, "status", "--porcelain") != "?? .weft/" {
						t.Fatal("workspace preparation changed source checkout")
					}
				})
			}
		}
	}
}

func policyWorkspace(t *testing.T, provider executor.Provisioner, token string) string {
	t.Helper()
	ref := executor.LeaseRef{Token: token, Generation: "1"}
	if managed, ok := provider.(executor.LeaseWorkspaceProvisioner); ok {
		var err error
		provider, err = managed.ScopeManagedLease(ref, time.Second, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
	}
	ws, err := provider.Provision(t.Context(), executor.ProvisionOpts{RunID: "policy-fixture", TaskID: "policy-fixture", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal(err)
	}
	return ws.RootDir
}

func TestWorkerWorkspacePolicyRefusalBoundaries(t *testing.T) {
	for _, policy := range []string{daemon.WorkspacePolicyWorktree, daemon.WorkspacePolicyDedicated} {
		for _, mode := range []string{"foreground", "detached", "headless", "register", "credential"} {
			t.Run(policy+"/"+mode, func(t *testing.T) {
				capacityLookup(t, daemon.DefaultConfig().Executors[0].Adapter)
				root := capacityDaemonDir(t, "workspace_policy: "+policy+"\n")
				t.Chdir(root)
				if mode == "foreground" || mode == "detached" || mode == "register" {
					previous := activeProjectLocation
					activeProjectLocation = &projectLocation{}
					t.Cleanup(func() { activeProjectLocation = previous })
				}
				registry := withTempRuntimeRegistry(t)
				reached, _ := admissionDiscovery(t)
				oldSpawn := spawnHeadlessWorker
				spawnHeadlessWorker = func(string, []string, string, time.Time, runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
					t.Error("refused policy spawned detached worker")
					return nil, errors.New("unexpected spawn")
				}
				t.Cleanup(func() { spawnHeadlessWorker = oldSpawn })
				stubWorkerOperators(t, workerOperatorStubs{register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
					t.Error("refused policy reached registration")
					return "", errors.New("unexpected registration")
				}})
				cmd := admissionWorkerCmd(filepath.Join(root, ".weft", "daemon.yaml"), mode == "detached")
				cmd.SetContext(t.Context())
				var err error
				switch mode {
				case "register":
					err = runWorkerRegister(cmd, "fixture-scope")
				case "headless":
					err = workspaceHeadlessRefusal(t, root)
				case "credential":
					t.Setenv("WEFT_WORKER_CREDENTIAL", "unusable-fixture")
					cfg, loadErr := loadDaemonConfig(root, "")
					if loadErr != nil {
						t.Fatal(loadErr)
					}
					err = runWorkerMode(cmd, cfg, root, executor.VerbosityQuiet, "fixture-worker", func() error {
						t.Error("refused worker published readiness")
						return nil
					}, runtimepath.Inputs{})
				default:
					cmd.SetArgs(nil)
					err = cmd.Execute()
				}
				if err == nil || !strings.Contains(err.Error(), "WORKER_WORKSPACE_REFUSED") || !strings.Contains(err.Error(), "remedy:") || *reached || commandExitCode(err) != 1 {
					t.Fatalf("startup refusal was hidden: reached=%t err=%v", *reached, err)
				}
				entries, listErr := registry.List()
				if listErr != nil || len(entries) != 0 {
					t.Fatalf("refused worker recorded readiness: %v, %v", entries, listErr)
				}
			})
		}
	}
}

func TestWorkerWorkspacePolicyUnknownShape(t *testing.T) {
	for _, policy := range []string{daemon.WorkspacePolicyShared, daemon.WorkspacePolicyWorktree, daemon.WorkspacePolicyDedicated} {
		for _, shape := range []string{"", "unknown"} {
			_, err := resolveWorkerWorkspacePolicy(policy, shape, 1)
			var refusal *WorkerWorkspaceError
			if !errors.As(err, &refusal) || refusal.Reason != workspaceUnknownShape || refusal.Policy != policy || refusal.Shape != shape || refusal.Remedy == "" {
				t.Fatalf("unknown shape selected a fallback: %v", err)
			}
		}
	}
}

func TestWorkerWorkspacePolicyInvalidSource(t *testing.T) {
	for _, policy := range []string{daemon.WorkspacePolicyShared, daemon.WorkspacePolicyWorktree, daemon.WorkspacePolicyDedicated} {
		for _, brokenMarker := range []bool{false, true} {
			root := t.TempDir()
			if brokenMarker {
				if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: missing\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			kind, err := resolveWorkerWorkspacePolicy(policy, workerlabels.ShapePersistentProject, 1)
			if err != nil {
				t.Fatal(err)
			}
			provider, err := buildWorkerProvisioner(t.Context(), workerWorkspacePlan{kind: kind, policy: policy, labels: map[string]string{workerlabels.LabelShape: workerlabels.ShapePersistentProject, coreworker.ProjectRootLabel: root}})
			var refusal *WorkerWorkspaceError
			if provider != nil || !errors.As(err, &refusal) || refusal.Reason != workspaceSourceNotGit || refusal.Cause == nil || refusal.Remedy == "" {
				t.Fatalf("invalid persistent source selected fallback: %T, %v", provider, err)
			}
		}
	}
}
