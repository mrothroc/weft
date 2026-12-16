package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/workerlabels"
)

func capacityCommittedRepo(t *testing.T, root string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cliartifact.InitGitRepoForCLI(t, root)
	cliWorkspaceGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
}

func TestWorkerWorkspaceAdmission(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	for _, shape := range []string{"unborn", "invalid-git", "inside-source", "relative-home"} {
		for _, mode := range []string{"foreground", "headless", "detached", "register", "credential"} {
			t.Run(shape+"/"+mode, func(t *testing.T) {
				capacityLookup(t, "codex")
				root := capacityProject(t, capacityYAML)
				t.Setenv("HOME", t.TempDir())
				switch shape {
				case "unborn":
					cliartifact.InitGitRepoForCLI(t, root)
				case "invalid-git":
					if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: missing-git-dir\n"), 0600); err != nil {
						t.Fatal(err)
					}
				default:
					capacityCommittedRepo(t, root)
					if shape == "inside-source" {
						t.Setenv("HOME", root)
					} else {
						t.Setenv("HOME", "relative-runtime")
					}
				}
				t.Chdir(root)
				reg := withTempRuntimeRegistry(t)
				discovery, _ := admissionDiscovery(t)
				stop := errors.New("unexpected detached spawn")
				oldSpawn := spawnHeadlessWorker
				spawned := false
				spawnHeadlessWorker = func(string, []string, string, time.Time, runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
					spawned = true
					return nil, stop
				}
				t.Cleanup(func() { spawnHeadlessWorker = oldSpawn })
				registered := false
				stubWorkerOperators(t, workerOperatorStubs{register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
					registered = true
					return "", errors.New("unexpected registration")
				}})
				cmd := admissionWorkerCmd(filepath.Join(root, ".weft", "daemon.yaml"), mode == "detached")
				cmd.SetContext(context.Background())
				cmd.SetErr(io.Discard)
				var err error
				bindProcessProject(t)
				switch mode {
				case "register":
					err = runWorkerRegister(cmd, "scope")
				case "credential":
					t.Setenv("WEFT_WORKER_CREDENTIAL", "unusable-fixture")
					err = runWorkerMode(cmd, capacityConfig(3, capacityExecutor("codex", "codex", 2)), root, executor.VerbosityDefault, "worker", func() error { t.Error("refused worker published readiness"); return nil }, runtimepath.Inputs{})
				default:
					if mode == "headless" {
						err = workspaceHeadlessRefusal(t, root)
					} else {
						cmd.SetArgs(nil)
						err = cmd.Execute()
					}
				}
				if spawned {
					t.Fatal("no detached spawn after workspace refusal")
				}
				if registered {
					t.Fatal("no registration after workspace refusal")
				}
				want := "select worker workspace"
				if shape == "unborn" {
					want = "needs at least one commit"
					if mode == "detached" {
						// The shared startup deadline also bounds the optional
						// unborn diagnostic probe. Its neutral refusal is valid;
						// attached modes above still pin the positive unborn hint.
						want = "cannot resolve HEAD"
					}
				}
				if shape == "relative-home" && (mode == "foreground" || mode == "headless" || mode == "detached") {
					// Startup enrollment validates its control directory before any creating
					// launch path, so it precedes workspace admission in these modes.
					want = "worker runtime HOME must be absolute"
				}
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("%s workspace admission: want %q, got %v", shape, want, err)
				}
				if shape == "unborn" && !strings.Contains(err.Error(), root) {
					t.Fatalf("unborn refusal missing source path: %v", err)
				}
				if *discovery {
					t.Fatal("workspace refusal reached plugin discovery")
				}
				entries, e := reg.List()
				if e != nil || len(entries) != 0 {
					t.Fatalf("refused worker published readiness: %v %v", entries, e)
				}
			})
		}
	}
}

func TestWorkerPreparedProvisionerWiring(t *testing.T) {
	source, err := workspaceGuardSource("daemon_worker.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	if strings.Contains(text, "provisionerForShape(") || !strings.Contains(text, "setup.provisioner") {
		t.Fatal("runWorkerMode must consume prepared provisioner without reselection")
	}
	if strings.Count(text, "identity := setup.identity") != 1 ||
		strings.Count(text, "loop := newWorkerLoopWithAdmission(pluginMgr, root, leaser, reporter, identity, func(id coreworker.WorkerIdentity) *coreworker.WorkerLoop {") != 1 {
		t.Fatal("loop must receive the prepared identity")
	}
	const builder = "return worker.NewWorkerLoop(leaser, reporter, lifecycle, engineFactory, provisioner, gateRunner,\n" +
		"\t\t\tid, id.MaxParallel, cfg.Worker.PollInterval, cfg.Worker.BackoffMax)"
	if strings.Count(text, builder) != 1 ||
		!strings.Contains(text, "func(id coreworker.WorkerIdentity) *coreworker.WorkerLoop {\n\t\t"+builder+"\n\t})") {
		t.Fatal("loop builder must pass its identity and use that identity's MaxParallel as capacity")
	}
	assertWorkerAdmissionPreservesIdentity(t, source)
}

func assertWorkerAdmissionPreservesIdentity(t *testing.T, source []byte) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "daemon_worker.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "newWorkerLoopWithAdmission" {
			continue
		}
		builds := 0
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok && id.Name == "identity" && n.Sel.Name == "Labels" {
					return false
				}
			case *ast.CallExpr:
				if builder, ok := n.Fun.(*ast.Ident); ok && builder.Name == "build" {
					if len(n.Args) == 1 {
						if id, ok := n.Args[0].(*ast.Ident); ok && id.Name == "identity" {
							builds++
							return false
						}
					}
					t.Fatal("admission must build with the prepared identity")
				}
			case *ast.Ident:
				if n.Name == "identity" || n.Name == "build" {
					t.Fatal("admission may only access identity.Labels and call build(identity)")
				}
			}
			return true
		})
		if builds != 1 {
			t.Fatal("admission must call build(identity) exactly once")
		}
		return
	}
	t.Fatal("missing worker admission builder")
}

func workspaceHeadlessRefusal(t *testing.T, root string) error {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	result := filepath.Join(t.TempDir(), "refusal.txt")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestWorkerWorkspaceHeadlessAdmissionChild$")
	cmd.Env = append(os.Environ(), "WEFT_TEST_WORKSPACE_HEADLESS_ROOT="+root, "WEFT_TEST_WORKSPACE_HEADLESS_RESULT="+result)
	controlR, controlW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	statusR, statusW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = controlR.Close(); _ = controlW.Close(); _ = statusR.Close(); _ = statusW.Close() }()
	if _, err = fmt.Fprintf(controlW, "START 1 admission %d\n", time.Now().Add(5*time.Second).UnixNano()); err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles = []*os.File{controlR, statusW}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("headless admission child: %v %s", err, output)
	}
	data, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	return errors.New(string(data))
}

func TestWorkerWorkspaceHeadlessAdmissionChild(t *testing.T) {
	root := os.Getenv("WEFT_TEST_WORKSPACE_HEADLESS_ROOT")
	if root == "" {
		t.Skip("headless capture runs in its own process")
	}
	boot, err := consumeHeadlessStartup()
	if err != nil {
		t.Fatal(err)
	}
	activeHeadlessStartup = boot
	capacityLookup(t, "codex")
	withTempRuntimeRegistry(t)
	_, _ = admissionDiscovery(t)
	cmd := admissionWorkerCmd(filepath.Join(root, ".weft", "daemon.yaml"), false)
	cmd.SetContext(context.Background())
	if err := cmd.Flags().Set(flagHeadlessWorkerID, "workspace-child"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set(flagHeadlessLogPath, filepath.Join(filepath.Dir(os.Getenv("WEFT_TEST_WORKSPACE_HEADLESS_RESULT")), "worker.log")); err != nil {
		t.Fatal(err)
	}
	cmd.SetArgs(nil)
	bindProcessProject(t)
	err = cmd.Execute()
	message := "startup admitted unavailable workspace"
	if err != nil {
		message = err.Error()
	}
	if err := os.WriteFile(os.Getenv("WEFT_TEST_WORKSPACE_HEADLESS_RESULT"), []byte(message), 0600); err != nil { // #nosec G703 -- the parent test sets this result path under its own t.TempDir.
		t.Fatal(err)
	}
}

func TestWorkerWorkspaceCapabilityAdmission(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := t.TempDir()
	capacityCommittedRepo(t, root)
	managed, err := provisionerForShape(workerlabels.ShapePersistentProject, root)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := executor.NewProvisioner(executor.ModeWorktree)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []executor.Provisioner{executor.NewTmpdirProvisioner(), legacy} {
		if err := validateWorkerProvisioner(t.Context(), workerlabels.ShapePersistentProject, root, p); err == nil {
			t.Fatalf("unavailable persistent workspace admitted: %T", p)
		}
	}
	if err := validateWorkerProvisioner(t.Context(), workerlabels.ShapePersistentProject, root, managed); err != nil {
		t.Fatal(err)
	}
	if err := validateWorkerProvisioner(t.Context(), workerlabels.ShapeEphemeralSandbox, "", executor.NewTmpdirProvisioner()); err != nil {
		t.Fatalf("ordinary ephemeral refused: %v", err)
	}
	setup, err := prepareWorkerExecution(t.Context(), capacityConfig(2, capacityExecutor("claude", "claude", 2)), root, "worker", executor.VerbosityDefault)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := setup.provisioner.(executor.LeaseWorkspaceProvisioner); !ok {
		t.Fatalf("prepared provider is not lease-managed: %T", setup.provisioner)
	}
}

func workspaceGuardSource(name string) ([]byte, error) {
	// Source guards observe the same replacement bytes as overlay test builds.
	for _, flag := range strings.Fields(os.Getenv("GOFLAGS")) {
		if overlay, ok := strings.CutPrefix(flag, "-overlay="); ok {
			data, err := os.ReadFile(overlay) // #nosec G703 -- GOFLAGS identifies the explicit source overlay supplied by the test runner.
			if err != nil {
				return nil, err
			}
			var mapping struct{ Replace map[string]string }
			if err := json.Unmarshal(data, &mapping); err != nil {
				return nil, err
			}
			path, err := filepath.Abs(name)
			if err != nil {
				return nil, err
			}
			if replacement, ok := mapping.Replace[path]; ok {
				return os.ReadFile(replacement)
			}
		}
	}
	return os.ReadFile(name)
}

func TestWorkerWorkspaceHeadFailureDiagnostic(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := t.TempDir()
	capacityCommittedRepo(t, root)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := prepareWorkerExecution(ctx, capacityConfig(2, capacityExecutor("claude", "claude", 2)), root, "worker", executor.VerbosityDefault)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("startup cancellation must remain wrapped: %v", err)
	}
	if strings.Contains(err.Error(), "at least one commit") {
		t.Fatalf("cancelled startup must not suggest a missing commit: %v", err)
	}
	if !strings.Contains(err.Error(), "cannot resolve HEAD of "+root) {
		t.Fatalf("cancelled startup lacks neutral HEAD diagnostic: %v", err)
	}
	managed, err := provisionerForShape(workerlabels.ShapePersistentProject, root)
	if err != nil {
		t.Fatal(err)
	}
	invalid := t.TempDir()
	err = validateWorkerProvisioner(t.Context(), workerlabels.ShapePersistentProject, invalid, managed)
	if err == nil || !strings.Contains(err.Error(), "cannot resolve HEAD of "+invalid) || strings.Contains(err.Error(), "at least one commit") {
		t.Fatalf("invalid repository requires neutral HEAD diagnostic without commit hint: %v", err)
	}
}

func TestDeclaredWorkspaceProfileMatchesProvisioner(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	root := committedRuntimeSource(t)
	declared := executor.ProcessDrainPolicy{Provider: "provider", HoldsUnknown: true}
	for _, kind := range []workerWorkspaceKind{workspaceProjectRoot, workspaceManaged, workspaceTmpdir} {
		plan := workerWorkspacePlan{kind: kind, labels: map[string]string{coreworker.ProjectRootLabel: root}}
		p, err := buildWorkerProvisioner(t.Context(), plan, inputs)
		if err != nil {
			t.Fatal(err)
		}
		identity := coreworker.WorkerIdentity{WorkerID: "worker", Labels: map[string]string{"existing": "unchanged"}}
		got, err := declaredWorkerWorkspaceIdentity(identity, kind, p, declared)
		if err != nil {
			t.Fatal(err)
		}
		want := public.ProcessDrainWorkspaceLeaseIsolated
		if kind == workspaceProjectRoot {
			want = public.ProcessDrainWorkspacePersistentRoot
		}
		if got.Labels[public.ProcessDrainWorkspaceLabel] != want || len(identity.Labels) != 1 {
			t.Fatal("selected implementation/profile mismatch or identity mutated")
		}
		legacy, err := declaredWorkerWorkspaceIdentity(identity, kind, p, executor.ProcessDrainPolicy{Provider: "old"})
		if err != nil || legacy.Labels[public.ExternalEffectWorkspaceKindLabel] != kind.String() ||
			legacy.Labels[public.ProcessDrainWorkspaceLabel] != "" || legacy.Labels["existing"] != "unchanged" {
			t.Fatal("legacy registration did not retain its labels and workspace kind", err)
		}
		layout, err := inputs.Paths.Layout()
		if err != nil {
			t.Fatal(err)
		}
		wantLocator := ""
		if kind == workspaceManaged {
			canonical, err := executor.CanonicalWorktreePath(layout.Workspaces())
			if err != nil {
				t.Fatal(err)
			}
			wantLocator = filepath.FromSlash(canonical)
		}
		if kind == workspaceTmpdir {
			// The tmpdir worker registers its private allocation root so
			// acquisition can record each run's exact allocation.
			wantLocator = layout.TmpdirAllocations()
			info, err := os.Lstat(wantLocator)
			if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
				t.Fatalf("tmpdir allocation root is not a private directory: %v, %v", info, err)
			}
		}
		if locator := legacy.Labels[public.ExternalEffectRuntimeLocatorLabel]; locator != wantLocator {
			t.Fatal("registered runtime locator does not match the selected provisioner")
		}
	}
	if _, err := declaredWorkerWorkspaceIdentity(coreworker.WorkerIdentity{}, workspaceManaged, coreworker.NewPersistentProjectProvisioner(root), declared); err == nil {
		t.Fatal("persistent adapter asserted isolation")
	}
	// Pin the actual startup composition, not just an unused mapping helper.
	source, err := workspaceGuardSource("daemon_worker.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	previous := -1
	for _, call := range []string{
		"identity, err = declaredWorkerWorkspaceIdentity(",
		"leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(",
		"provisioner, err = bindWorkerWorkspaceAdmission(",
		"loop := newWorkerLoopWithAdmission(",
	} {
		at := strings.Index(text, call)
		if strings.Count(text, call) != 1 || at <= previous {
			t.Fatalf("shipped registration/provisioner bypasses captured profile/admission at %q", call)
		}
		previous = at
	}
}

func TestWorkerExternalEffectWorkspaceKindWithoutProcessDrain(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	root := committedRuntimeSource(t)
	for _, tc := range []struct {
		kind workerWorkspaceKind
		want string
	}{
		{workspaceManaged, "managed_worktree"},
		{workspaceTmpdir, "tmpdir"},
		{workspaceProjectRoot, "project_root"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			plan := workerWorkspacePlan{kind: tc.kind, labels: map[string]string{coreworker.ProjectRootLabel: root}}
			p, err := buildWorkerProvisioner(t.Context(), plan, inputs)
			if err != nil {
				t.Fatal(err)
			}
			identity := coreworker.WorkerIdentity{Labels: map[string]string{public.ExternalEffectWorkspaceKindLabel: "unverified"}}
			got, err := declaredWorkerWorkspaceIdentity(identity, tc.kind, p, executor.ProcessDrainPolicy{})
			if err != nil {
				t.Fatal(err)
			}
			if label := got.Labels[public.ExternalEffectWorkspaceKindLabel]; label != tc.want {
				t.Fatalf("workspace kind without process drain = %q, want %q", label, tc.want)
			}
			if identity.Labels[public.ExternalEffectWorkspaceKindLabel] != "unverified" || got.Labels[public.ProcessDrainWorkspaceLabel] != "" {
				t.Fatal("registration changed the input identity or declared process drain")
			}
		})
	}
}
