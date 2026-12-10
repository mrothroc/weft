package cliartifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func deltaControlContext(t *testing.T) BuildContext {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owned, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owned.Close() }()
	for _, dir := range []string{"internal/cli", "internal/testutil/cliartifact"} {
		if err = owned.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a.go", "b.go", "go.mod", "go.sum"} {
		data := []byte("fixture\n")
		if name == "go.mod" {
			data = []byte("module fixture\ngo 1.27.0\n")
		}
		if err = owned.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return BuildContext{Schema: 1, Root: root, Cwd: root, CompilerFlags: []string{}, CompilerEnvironmentFlags: []string{}, BuildEnvironment: map[string]string{"GOWORK": "off"}}
}
func deltaControlOverlay(t *testing.T, c BuildContext, name, body string) string {
	t.Helper()
	replacement := filepath.Join(t.TempDir(), "replacement.go")
	deltaControlWrite(t, replacement, []byte(body))
	raw, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{filepath.Join(c.Root, name): replacement}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "overlay.json")
	deltaControlWrite(t, path, raw)
	return path
}
func deltaControlRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("expected %q refusal, got %v", reason, err)
	}
	t.Logf("WATCHED refusal: %v", err)
}

type deltaProcessCase struct {
	name string
	run  func(*testing.T)
}

// Platform registrations are immutable before TestMain; no test swaps a seam.
var deltaProcessCases []deltaProcessCase
var deltaUnitCases []deltaProcessCase

func deltaControlWrite(t *testing.T, path string, raw []byte) {
	t.Helper()
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err = root.WriteFile(filepath.Base(path), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func testDeltaReceipt(t *testing.T) {
	c := deltaControlContext(t)
	p, err := prepareDriverInputs(c, Default, nil, []string{"GOWORK=off"})
	if err != nil {
		t.Fatal(err)
	}
	p.Environment = replaceEnv(p.Environment, contextEnv, filepath.Join(c.Root, "context.json"))
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	deltaControlWrite(t, filepath.Join(c.Root, "context.json"), raw)
	replace := map[string]string{}
	for name, body := range p.Overlay {
		leaf := filepath.Join(c.Root, fmt.Sprintf("copy-%d.go", len(replace)))
		deltaControlWrite(t, leaf, body)
		replace[name] = leaf
	}
	raw, err = json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(c.Root, "executed-overlay.json")
	deltaControlWrite(t, overlay, raw)
	args := append(append([]string{}, p.Flags...), "-overlay", overlay, "-o", filepath.Join(c.Root, "binary"), "./internal/cli")
	actual, err := recordDriverInputs(c.Root, p.Environment, args)
	if err != nil {
		t.Fatal(err)
	}
	if actual == nil {
		t.Fatal("actual receipt omitted effective inputs")
	}
	if err = verifyEffectiveDriverInputs(p.Inputs, *actual); err != nil {
		t.Fatal(err)
	}
	expected := driverDeltaAttestation{Kind: Default, ObservedKind: Default, Digest: effectiveDriverDigest(*actual), ObservedDigest: effectiveDriverDigest(*actual)}
	if err = verifyDeltaAttestation(*actual, expected); err != nil {
		t.Fatal(err)
	}
	bad := expected
	bad.ObservedDigest = "stale"
	deltaControlRefusal(t, verifyDeltaAttestation(*actual, bad), "independent driver delta probe mismatch")
	for name := range replace {
		if strings.HasSuffix(name, deltaEntrySource) {
			delete(replace, name)
		}
	}
	raw, err = json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		t.Fatal(err)
	}
	deltaControlWrite(t, overlay, raw)
	_, err = recordDriverInputs(c.Root, p.Environment, args)
	deltaControlRefusal(t, err, "driver delta provenance mismatch")
}
func testDeltaOverride(t *testing.T) {
	c := deltaControlContext(t)
	c.GoSHA = "compiler"
	binary := filepath.Join(c.Root, "binary")
	deltaControlWrite(t, binary, []byte("compiled fixture"))
	inputs := EffectiveDriverInputs{ContextDigest: contextDigest(c), Delta: EnrollmentOverlay, Overlay: map[string]string{}}
	a := DriverAttestation{Digest: contextDigest(c), ExecutableSHA: bytesDigest([]byte("compiled fixture"))}
	d := driverDeltaAttestation{Kind: inputs.Delta, ObservedKind: inputs.Delta, Digest: effectiveDriverDigest(inputs), ObservedDigest: effectiveDriverDigest(inputs)}
	r := compileReceipt{ProgramSHA: c.GoSHA, ExecutableSHA: a.ExecutableSHA, Effective: &inputs, Args: []string{"test", "-c"}}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(c.Root, "driver-recipe-"+strings.Repeat("0", 64)+".json")
	deltaControlWrite(t, receiptPath, raw)
	valid := verifiedDriver{Recipe: r, ContextDigest: contextDigest(c), SourceSHA: c.SourceSHA, RecipeSHA: bytesDigest(raw), Attestation: a, Inputs: inputs, DeltaAttestation: d, ReceiptPath: receiptPath}
	write := func(v verifiedDriver) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		deltaControlWrite(t, binary+".verified.json", raw)
	}
	write(valid)
	if err = verifyCLIOverrideAt(c, binary, c.Root); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, reason string
		mutate       func(*verifiedDriver)
	}{
		{"context", "CLI override context or source mismatch", func(v *verifiedDriver) { v.ContextDigest = "stale" }},
		{"output", "CLI override executable changed", func(v *verifiedDriver) { v.Recipe.ExecutableSHA = "other" }},
		{"recipe", "CLI override recipe changed", func(v *verifiedDriver) { v.Recipe.Args = []string{"build"} }},
		{"attestation", "independent driver delta probe mismatch", func(v *verifiedDriver) { v.DeltaAttestation.ObservedDigest = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := valid
			tc.mutate(&v)
			write(v)
			deltaControlRefusal(t, verifyCLIOverrideAt(c, binary, c.Root), tc.reason)
		})
	}
	write(valid)
}
func testDeltaChildren(t *testing.T) {
	children := driverChildren()
	output := strings.Join(children, "\n") + "\n"
	required := []string{"TestAdhocEnrollProcess", "TestDisabledPluginCLIChild", "TestIssuerContextProviderProcess", "TestRuntimeContainmentBeforeBootstrapChild", "TestStorageReadCLIChild", "TestTasksDispatchRangeOutputFailureChild"}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		required = append(required, "TestSchedulerProcessHelper", "TestSingleShotSignalHelper")
	}
	if len(children) != len(phase1DriverChildren())+len(required) {
		t.Fatal("unexpected B inventory size")
	}
	for _, name := range required {
		if strings.Count(output, name+"\n") != 1 {
			t.Fatalf("B child omitted from requirement: %s", name)
		}
	}
	if err := validateChildList(output, children); err != nil {
		t.Fatal(err)
	}
	for _, name := range children {
		t.Run(name, func(t *testing.T) {
			for _, bad := range []string{strings.Replace(output, name+"\n", "", 1), output + name + "\n", strings.Replace(output, name+"\n", name+"Other\n", 1)} {
				deltaControlRefusal(t, validateChildList(bad, children), "missing, ambiguous or unanchored child")
			}
		})
	}
}

func testPhase2BDelta(t *testing.T) {
	t.Run("r27_environment", testR27Environment)
	for _, tc := range deltaUnitCases {
		t.Run(tc.name, tc.run)
	}
	t.Run("executed_receipt", testDeltaReceipt)
	t.Run("override", testDeltaOverride)
	t.Run("children", testDeltaChildren)
	t.Run("cover_without_parent_inputs", func(t *testing.T) {
		c := deltaControlContext(t)
		c.Mode = BuildMode{Cover: true, CoverMode: "set"}
		p, err := prepareDriverInputs(c, Default, nil, []string{"GOWORK=off"})
		if err != nil {
			t.Fatal(err)
		}
		if !p.Inputs.Mode.Cover || p.Inputs.Mode.CoverPkg != "./internal/cli" {
			t.Fatalf("coverage inferred from parent files instead of request: %+v", p.Inputs.Mode)
		}
	})
	if os.Getenv("GO_WEFT_P2_DRIVER_PROCESS") == "1" {
		if len(deltaProcessCases) == 0 {
			t.Fatal("coordinator process controls require Unix")
		}
		for _, tc := range deltaProcessCases {
			t.Run(tc.name, tc.run)
		}
	}

	t.Run("caller_cancellation", func(t *testing.T) {
		t.Run("before_compile", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			called := false
			if _, err := RunCLICompileContext(ctx, nil, EnrollmentWAL); !errors.Is(err, context.Canceled) {
				t.Fatalf("public entry lost pre-cancelled caller: %v", err)
			}
			_, err := compileDriverArtifact(ctx, driverPlan{}, func(context.Context, string, []string, map[string][]byte, []string, []string) (string, error) {
				called = true
				return "", nil
			})
			if !errors.Is(err, context.Canceled) || called {
				t.Fatalf("cancel before compile lost: err=%v called=%v", err, called)
			}
		})
		t.Run("during_compile", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := compileDriverArtifact(ctx, driverPlan{}, func(received context.Context, _ string, _ []string, _ map[string][]byte, _ []string, _ []string) (string, error) {
					close(started)
					select {
					case <-received.Done():
						return "", received.Err()
					case <-time.After(time.Second):
						return "", errors.New("compile did not receive cancellation")
					}
				})
				done <- err
			}()
			<-started
			cancel()
			err := <-done
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel during compile lost: %v", err)
			}
		})
	})

	t.Run("overlay_identity", func(t *testing.T) {
		c := deltaControlContext(t)
		c.CompilerFlags = []string{"-overlay=" + deltaControlOverlay(t, c, "a.go", "parent")}
		fixture := []string{"-p=1", "-overlay=" + deltaControlOverlay(t, c, "b.go", "fixture")}
		p, err := prepareDriverInputs(c, EnrollmentOverlay, fixture, []string{"GOWORK=off"})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Inputs.Overlay) != 2 || p.Inputs.Overlay[filepath.Join(c.Root, "a.go")] != bytesDigest([]byte("parent")) || p.Inputs.Overlay[filepath.Join(c.Root, "b.go")] != bytesDigest([]byte("fixture")) {
			t.Fatalf("complete disjoint overlay map lost: %+v", p.Inputs)
		}
		bad := p.Inputs
		bad.Overlay = map[string]string{filepath.Join(c.Root, "a.go"): "changed"}
		deltaControlRefusal(t, verifyEffectiveDriverInputs(p.Inputs, bad), "effective driver inputs mismatch")
	})
	t.Run("mode_replay", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			flags  []string
			mutate func(*EffectiveDriverInputs)
		}{
			{"race", []string{"-race"}, func(i *EffectiveDriverInputs) { i.Mode.Race = false }},
			{"tags", []string{"-tags=p2bc1,fixture"}, func(i *EffectiveDriverInputs) { i.Mode.Tags = "other" }},
			{"cover", []string{"-cover", "-covermode=count"}, func(i *EffectiveDriverInputs) { i.Mode.Cover = false }},
			{"gcflags", []string{"-gcflags=all=-N -l"}, func(i *EffectiveDriverInputs) { i.Mode.GCFlags = "" }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := deltaControlContext(t)
				var err error
				c.CompilerFlags, c.Mode, err = classifyFlags(tc.flags)
				if err != nil {
					t.Fatal(err)
				}
				p, err := prepareDriverInputs(c, Default, nil, []string{"GOWORK=off"})
				if err != nil {
					t.Fatal(err)
				}
				want := c.Mode
				if want.Cover && want.CoverPkg == "" {
					want.CoverPkg = "./internal/cli"
				}
				if p.Inputs.Mode != want {
					t.Fatalf("captured mode lost: got %+v want %+v", p.Inputs.Mode, want)
				}
				bad := p.Inputs
				tc.mutate(&bad)
				deltaControlRefusal(t, verifyEffectiveDriverInputs(p.Inputs, bad), "effective driver inputs mismatch")
			})
		}
	})
	t.Run("scheduling_limit", func(t *testing.T) {
		c := deltaControlContext(t)
		c.CompilerFlags = []string{"-p=4"}
		p, err := prepareDriverInputs(c, EnrollmentOverlay, []string{"-p=1", "-overlay=" + deltaControlOverlay(t, c, "a.go", "fixture")}, []string{"GOWORK=off"})
		if err != nil {
			t.Fatal(err)
		}
		if p.Inputs.Parallelism != "1" {
			t.Fatalf("stricter scheduling lost: %+v", p.Inputs)
		}
		bad := p.Inputs
		bad.Parallelism = "4"
		deltaControlRefusal(t, verifyEffectiveDriverInputs(p.Inputs, bad), "effective driver inputs mismatch")
	})
	t.Run("collision", func(t *testing.T) {
		c := deltaControlContext(t)
		name := "internal/testutil/cliartifact/build_context.go"
		if err := os.MkdirAll(filepath.Join(c.Root, filepath.Dir(name)), 0700); err != nil {
			t.Fatal(err)
		}
		c.CompilerFlags = []string{"-overlay=" + deltaControlOverlay(t, c, name, "collision")}
		_, err := prepareDriverInputs(c, Default, nil, []string{"GOWORK=off"})
		deltaControlRefusal(t, err, "driver provenance overlay collision")
	})
	t.Run("ordinary_overlay_conflict", func(t *testing.T) {
		for _, body := range []string{"parent", "different"} {
			t.Run(body, func(t *testing.T) {
				c := deltaControlContext(t)
				c.CompilerFlags = []string{"-overlay=" + deltaControlOverlay(t, c, "a.go", "parent")}
				_, err := prepareDriverInputs(c, EnrollmentOverlay, []string{"-p=1", "-overlay=" + deltaControlOverlay(t, c, "a.go", body)}, []string{"GOWORK=off"})
				deltaControlRefusal(t, err, "ordinary source overlay collision")
			})
		}
	})
	t.Run("wal_modfile", func(t *testing.T) {
		c := deltaControlContext(t)
		private, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mod := filepath.Join(private, "go.mod")
		sum := filepath.Join(private, "go.sum")
		deltaControlWrite(t, mod, []byte("module fixture\ngo 1.27.0\n"))
		deltaControlWrite(t, sum, []byte("fixture\n"))
		work := filepath.Join(c.Root, "go.work")
		deltaControlWrite(t, work, []byte("go 1.27.0\nuse .\n"))
		c.BuildEnvironment["GOWORK"] = work
		p, err := prepareDriverInputs(c, EnrollmentWAL, []string{"-p=2", "-modfile=" + mod, "-overlay=" + deltaControlOverlay(t, c, "a.go", "wal")}, []string{"GOWORK=ignored"})
		if err != nil {
			t.Fatal(err)
		}
		if p.Inputs.Workspace.Path != "off" || p.Inputs.Modfile.Path != mod || p.Inputs.Modsum.Path != sum || p.Inputs.Modsum.SHA256 != bytesDigest([]byte("fixture\n")) {
			t.Fatalf("WAL effective graph lost: %+v", p.Inputs)
		}
		bad := p.Inputs
		bad.Modsum.SHA256 = "changed"
		deltaControlRefusal(t, verifyEffectiveDriverInputs(p.Inputs, bad), "effective driver inputs mismatch")
		bad = p.Inputs
		bad.Workspace.Path = ""
		deltaControlRefusal(t, verifyEffectiveDriverInputs(p.Inputs, bad), "effective driver inputs mismatch")
	})
	t.Run("parent_modfile_conflict", func(t *testing.T) {
		for _, where := range []string{"argv", "GOFLAGS"} {
			t.Run(where, func(t *testing.T) {
				c := deltaControlContext(t)
				parent := "-modfile=" + filepath.Join(c.Root, "go.mod")
				if where == "argv" {
					c.CompilerFlags = []string{parent}
				} else {
					c.CompilerEnvironmentFlags = []string{parent}
				}
				_, err := prepareDriverInputs(c, EnrollmentWAL, []string{"-p=2", parent, "-overlay=" + deltaControlOverlay(t, c, "a.go", "wal")}, []string{"GOWORK=off"})
				deltaControlRefusal(t, err, "parent modfile conflicts with EnrollmentWAL")
			})
		}
	})
}
