package cliartifact

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCLIArtifactDriverBuildMode(t *testing.T) {
	if scenario := os.Getenv("GO_WEFT_R15_CHILD"); scenario != "" {
		testR15Child(t, scenario)
		return
	}
	if os.Getenv("GO_WEFT_ARTIFACT_RACE_CHILD") == "1" {
		var value int
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 10000 {
					value++
				}
			}()
		}
		wg.Wait()
		fmt.Println(value)
		return
	}
	t.Run("phase2_B_delta", testPhase2BDelta)
	t.Run("phase2_B_owner", testPhase2BOwner)
	t.Run("r17_digest_cache", testVerifiedDigestCache)
	t.Run("r15_entry_ticket", testR15EntryTicket)
	t.Run("r15_acquisition", testR15Acquisition)
	t.Run("owned_paths", testOwnedPaths)
	t.Run("r8_shim", testGoShimBinding)
	t.Run("r7_tools", testUnresolvedToolInputs)
	if compiledRace {
		t.Run("race_detector_child", func(t *testing.T) {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestCLIArtifactDriverBuildMode$")
			cmd.Env = replaceEnv(os.Environ(), "GO_WEFT_ARTIFACT_RACE_CHILD", "1")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "DATA RACE") {
				t.Fatalf("racy child did not fail: %v: %s", err, out)
			}
			t.Log("WATCHED refusal: independent racy child failed under race instrumentation")
		})
	}
	if os.Getenv(contextEnv) != "" {
		t.Run("actual_driver", func(t *testing.T) {
			c, err := loadBuildContext()
			if err != nil {
				t.Fatal(err)
			}
			path, err := CLIExecutable()
			if err != nil {
				t.Fatal(err)
			}
			if path == "" {
				t.Fatal("missing acquired CLI driver")
			}
			raw, err := os.ReadFile(path + ".verified.json")
			if err != nil {
				t.Fatal(err)
			}
			var v verifiedDriver
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			if v.ContextDigest != contextDigest(c) || v.SourceSHA != c.SourceSHA || v.RecipeSHA == "" || v.Recipe.ExecutableSHA != v.Attestation.ExecutableSHA {
				t.Fatal("verified driver lost recipe binding")
			}
			t.Logf("verified CLI driver mode: %+v; receipt: %s", c.Mode, raw)
		})
	}

	t.Run("mode_flag_replay", func(t *testing.T) {
		flags, mode, err := classifyFlags([]string{"-race", "-coverprofile=coverage.out", "-tags=phase1", "-gcflags=all=-N -l", "-run=TestOnly", "./internal/cli/processtest"})
		if err != nil {
			t.Fatal(err)
		}
		if !mode.Race || !mode.Cover || mode.CoverMode != "atomic" || mode.Tags != "phase1" || mode.GCFlags != "all=-N -l" {
			t.Fatalf("mode lost: %+v", mode)
		}
		if strings.Contains(strings.Join(flags, " "), "coverage.out") || strings.Contains(strings.Join(flags, " "), "TestOnly") {
			t.Fatal("runtime output/selection leaked into compiler flags")
		}
	})
	t.Run("unsupported_and_missing", func(t *testing.T) {
		if _, _, err := classifyFlags([]string{"-future-compiler-flag"}); err == nil {
			t.Fatal("unknown flag accepted")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
		t.Setenv(contextEnv, "")
		if _, err := loadBuildContext(); err == nil {
			t.Fatal("missing context accepted")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	})
	t.Run("context_freshness", func(t *testing.T) {
		root := t.TempDir()
		if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		source := filepath.Join(root, "source.go")
		if err := os.WriteFile(source, []byte("package fixture\n"), 0600); err != nil {
			t.Fatal(err)
		}
		goFile := filepath.Join(root, "compiler")
		input := filepath.Join(root, "input")
		for _, path := range []string{goFile, input} {
			if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		c := BuildContext{Schema: 1, Root: root, Go: goFile, Inputs: map[string]string{}}
		var err error
		c.SourceSHA, err = sourceDigest(root)
		if err != nil {
			t.Fatal(err)
		}
		c.GoSHA, err = fileDigest(goFile)
		if err != nil {
			t.Fatal(err)
		}
		c.Inputs[input], err = fileDigest(input)
		if err != nil {
			t.Fatal(err)
		}
		digest := contextDigest(c)
		if err := validateBuildContext(c, digest); err != nil {
			t.Fatal(err)
		}
		if err := validateBuildContext(c, "stale"); err == nil {
			t.Fatal("stale manifest accepted")
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
		owned, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = owned.Close() }()
		for _, path := range []string{input, goFile, source} {
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := owned.WriteFile(filepath.Base(path), []byte("changed"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := validateBuildContext(c, digest); err == nil {
				t.Fatalf("changed input accepted: %s", path)
			} else {
				t.Logf("WATCHED refusal: %v", err)
			}
			if err := owned.WriteFile(filepath.Base(path), original, 0600); err != nil {
				t.Fatal(err)
			}
		}
	})
	base := BuildContext{Schema: 1, BuildEnvironment: map[string]string{"GOVERSION": "fixture-toolchain"}, Mode: BuildMode{Race: true, Cover: true, CoverMode: "atomic", Tags: "phase1", GCFlags: "all=-N"}}
	valid := DriverAttestation{Toolchain: "fixture-toolchain", Digest: contextDigest(base), Race: true, CoverMode: "atomic", Tags: "phase1", GCFlags: "all=-N"}
	t.Run("executed_recipe", func(t *testing.T) {
		c := BuildContext{GoSHA: "compiler", Mode: BuildMode{Race: true}, CompilerFlags: []string{"-race=true"}, CompilerEnvironmentFlags: []string{"-race=true"}}
		env := []string{"GOFLAGS=-race"}
		args := []string{"test", "-c", "-race", "./internal/cli"}
		r := compileReceipt{ProgramSHA: c.GoSHA, Directory: "root", EnvironmentSHA: environmentDigest(env), ExecutableSHA: "binary", Args: args}
		if err := verifyCompileReceipt(c, r, "root", env, args, "binary"); err != nil {
			t.Fatal(err)
		}
		for _, mutate := range []func(*compileReceipt){
			func(r *compileReceipt) { r.Args = []string{"test", "-c", "./internal/cli"} },
			func(r *compileReceipt) { r.EnvironmentSHA = "changed" }, func(r *compileReceipt) { r.ProgramSHA = "changed" },
			func(r *compileReceipt) { r.Directory = "changed" }, func(r *compileReceipt) { r.ExecutableSHA = "changed" },
		} {
			bad := r
			mutate(&bad)
			if err := verifyCompileReceipt(c, bad, "root", env, args, "binary"); err == nil {
				t.Fatal("executed recipe drift accepted")
			} else {
				t.Logf("WATCHED refusal: %v", err)
			}
		}
	})
	t.Run("matching_mode", func(t *testing.T) {
		if err := verifyDriverMode(base, valid); err != nil {
			t.Fatal(err)
		}
	})
	cases := []struct {
		name   string
		mutate func(*DriverAttestation)
	}{
		{"toolchain_mismatch", func(a *DriverAttestation) { a.Toolchain = "other" }},
		{"race_mismatch", func(a *DriverAttestation) { a.Race = false }},
		{"coverage_mismatch", func(a *DriverAttestation) { a.CoverMode = "set" }},
		{"tag_probe_mismatch", func(a *DriverAttestation) { a.TagProbe = true }},
		{"tags_mismatch", func(a *DriverAttestation) { a.Tags = "other" }},
		{"gcflags_mismatch", func(a *DriverAttestation) { a.GCFlags = "" }},
		{"digest_mismatch", func(a *DriverAttestation) { a.Digest = "stale" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := valid
			tc.mutate(&a)
			err := verifyDriverMode(base, a)
			if err == nil {
				t.Fatalf("accepted invalid driver mode: %s", tc.name)
			}
			t.Logf("WATCHED refusal [%s]: %s", tc.name, err)
		})
	}
}

func TestCLIArtifactExplicitRepositoryRoot(t *testing.T) {
	if rc := Run("", func() int { return 0 }); rc == 0 {
		t.Fatal("missing runner root accepted")
	}
	for _, invalid := range []string{"", "../cli", "other/package"} {
		if _, err := RepositoryRoot(invalid); err == nil {
			t.Fatalf("invalid composition root accepted: %q", invalid)
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	}
	want, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"internal/cli/enrolltest", "internal/cli/foregroundtest", "internal/cli/recoverytest"} {
		if actual, err := RepositoryRoot(path); err != nil || actual != want {
			t.Errorf("composition root %s = %q, %v, want %q", path, actual, err, want)
		}
	}
	got, err := RepositoryRoot("internal/testutil/cliartifact")
	if err != nil || got != want || RepositoryPath("go.mod") != filepath.Join(want, "go.mod") {
		t.Fatalf("explicit root lost: got %q, want %q, error %v", got, want, err)
	}
	// The cwd adapter changes only an inherited directory, retaining argv/env.
	cmd := exec.Command("unused", "arg")
	cmd.Env = []string{"BOUNDARY=kept"}
	if InOriginalCLIDir(cmd) != cmd || cmd.Dir != filepath.Join(want, "internal/cli") || cmd.Args[1] != "arg" || cmd.Env[0] != "BOUNDARY=kept" {
		t.Fatal("cwd adapter changed command")
	}
	t.Run("explicit_directory_refused", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("explicit directory overwritten")
			}
		}()
		InOriginalCLIDir(&exec.Cmd{Dir: t.TempDir()})
	})
}

func TestCLIArtifactMissingChildAndCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		required     []string
		bad          bool
	}{
		{"exact", "TestChild\n", []string{"TestChild"}, false},
		{"missing", "testing: warning: no tests to run\nPASS\n", []string{"TestChild"}, true},
		{"partial", "TestChildOther\n", []string{"TestChild"}, true},
		{"duplicate", "TestChild\nTestChild\n", []string{"TestChild"}, true},
		{"pattern", "TestChild\n", []string{"Test.*"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateChildList(tc.output, tc.required)
			if (err != nil) != tc.bad {
				t.Fatalf("child admission = %v, bad=%v", err, tc.bad)
			}
			if err != nil {
				t.Logf("WATCHED refusal: %v", err)
			}
		})
	}
	// A successful process with no selected child must not pass the completion oracle.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"TestArtifactIdleChild", "TestCLIArtifactNoSuchChild"} {
		cmd := exec.CommandContext(t.Context(), self, "-test.v", "-test.run=^"+name+"$")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child: %v: %s", err, out)
		}
		reached := strings.Contains(string(out), "--- PASS: "+name+" ")
		if reached != (name == "TestArtifactIdleChild") {
			t.Fatalf("missing child completion detection: %s", out)
		}
	}
}

func TestCLIArtifactCleanupAcrossCounts(t *testing.T) {
	if os.Getenv("GO_WEFT_ARTIFACT_CLEANUP_CHILD") == "1" {
		_ = artifactKey("cleanup", nil, nil, nil)
		if artifacts.sourceError != nil {
			t.Fatal(artifacts.sourceError)
		}
		fmt.Println("ARTIFACT_CLEANUP=" + artifacts.dir)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestCLIArtifactCleanupAcrossCounts$", "-test.count=2")
	cmd.Env = replaceEnv(os.Environ(), "GO_WEFT_ARTIFACT_CLEANUP_CHILD", "1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("count child: %v: %s", err, out)
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "ARTIFACT_CLEANUP=") {
			paths = append(paths, strings.TrimPrefix(line, "ARTIFACT_CLEANUP="))
		}
	}
	if len(paths) != 2 || paths[0] == "" || paths[0] != paths[1] {
		t.Fatalf("count lifecycle mismatch: %s", out)
	}
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatalf("artifact survived TestMain cleanup: %s, %v", paths[0], err)
	}
}

func TestCLIArtifactBuildFailureReachesWaiters(t *testing.T) {
	key := ArtifactKey("./cmd/weft", []string{"build", "-phase1-invalid-build"}, nil, nil)
	artifacts.Lock()
	before := artifacts.builds[key]
	artifacts.Unlock()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, err := BuildArtifact(t.Context(), "./cmd/weft", []string{"build", "-phase1-invalid-build"}, nil, nil)
			if path != "" {
				t.Error("failed build published")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err == nil {
			t.Fatal("waiter received success for failed build")
		}
		t.Logf("WATCHED refusal: %v", err)
	}
	artifacts.Lock()
	defer artifacts.Unlock()
	if artifacts.builds[key] != before+4 || artifacts.paths[key] != "" {
		t.Fatal("failed result cached or waiter bypassed")
	}
}

func TestCLIArtifactRouteKinds(t *testing.T) {
	const cli = "wefthq.dev/weft/internal/cli"
	const support = "wefthq.dev/weft/internal/testutil/cliartifact"
	for _, kind := range []string{"cli-replacement", "support-self-exec", "explicit-fixture-build", "external-tool", "command-shape-probe", "artifact-control"} {
		target := "fixture"
		if kind == "cli-replacement" {
			target = cli
		}
		if kind == "support-self-exec" {
			target = support
		}
		bc1, err := routePolicy(kind, target)
		if err != nil || bc1 != (kind == "cli-replacement") {
			t.Fatalf("%s policy: %v %v", kind, bc1, err)
		}
	}
	for _, pair := range [][2]string{{"unknown", "fixture"}, {"explicit-fixture-build", cli}, {"cli-replacement", "fixture"}, {"support-self-exec", "fixture"}} {
		if _, err := routePolicy(pair[0], pair[1]); err == nil {
			t.Fatalf("unclassified route accepted: %v", pair)
		} else {
			t.Logf("WATCHED refusal: %v", err)
		}
	}
}
