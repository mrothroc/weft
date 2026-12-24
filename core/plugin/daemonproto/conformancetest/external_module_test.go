package conformancetest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeRoot(root *os.Root, name string, content []byte) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(content)
	return errors.Join(writeErr, file.Close())
}
func copyModule(source, destination string) error {
	from, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	if err = os.MkdirAll(destination, 0700); err != nil {
		return err
	}
	to, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	return fs.WalkDir(from.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if name == "." {
				return nil
			}
			return to.Mkdir(name, 0700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("nonregular module input %s", name)
		}
		content, err := fs.ReadFile(from.FS(), name)
		if err != nil {
			return err
		}
		return writeRoot(to, name, content)
	})
}
func externalProvider(t *testing.T, fault string) ([]byte, error) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate conformance module")
	}
	core := filepath.Clean(filepath.Join(filepath.Dir(file), "../../.."))
	temp := t.TempDir()
	copyRoot := filepath.Join(temp, "core")
	if err := copyModule(core, copyRoot); err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(temp, "provider")
	if err := copyModule(filepath.Join(copyRoot, "plugin/daemonproto/conformancetest/testdata/provider"), provider); err != nil {
		t.Fatal(err)
	}
	providerRoot, err := os.OpenRoot(provider)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = providerRoot.Close() }()
	data, err := fs.ReadFile(providerRoot.FS(), "go.mod")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, []byte("\nreplace wefthq.dev/weft/core => "+strconv.Quote(filepath.ToSlash(copyRoot))+"\n")...)
	if err = writeRoot(providerRoot, "go.mod", data); err != nil {
		t.Fatal(err)
	}
	// Capture the existing module cache before replacing HOME. GOPROXY=off
	// permits only this cache; checksum/VCS network lookups are disabled too.
	// -mod=mod permits the temporary fake module to
	// record transitive requirements/sums offline instead of modifying checkout files.
	cache, err := exec.CommandContext(t.Context(), "go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(temp, "home")
	if err = os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	env := []string{}
	override := map[string]string{"HOME": home, "WEFT_HOME": filepath.Join(home, ".weft"), "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOPRIVATE": "", "GONOPROXY": "none", "GOVCS": "*:off", "GOFLAGS": "-mod=mod", "GOMODCACHE": strings.TrimSpace(string(cache)), "CONFORMANCE_FAULT": fault, "WEFT_RUNTIME_DIR": filepath.Join(home, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "bundled")}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if _, replace := override[key]; !replace {
			env = append(env, pair)
		}
	}
	for key, value := range override {
		env = append(env, key+"="+value)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "./...")
	cmd.Dir = provider
	cmd.Env = env
	return cmd.CombinedOutput()
}

// TestExternalProvider is run by make check's check-modules core go test step.
// It executes, rather than merely compiling, the separately named module.
func TestExternalProvider(t *testing.T) {
	output, err := externalProvider(t, "")
	if err != nil {
		t.Fatalf("offline external provider: %v\n%s", err, output)
	}
	for _, name := range []string{"guarded-dispatch-mode-advertisement", "acceptance-lost-reply-replay", "stale-handle-before-duplicate", "artifact-provider-contract", "artifact-protected-prepare", "canonical-json-0", "scheduler-stale-terminal", "scheduler-buffered-progress", "scheduler-rollback-barrier", "scheduler-positive-control"} {
		if !strings.Contains(string(output), "--- PASS: TestConformance/"+name) {
			t.Fatalf("external suite did not execute %s:\n%s", name, output)
		}
	}
	for _, name := range []string{"contract-required", "issuer-authentication", "request-binding", "namespace-lifetime", "cross-lease", "expiry-boundary", "reserve-apply-release-cancel", "exact-replay", "conflicting-reuse", "concurrent-consume", "cancel-before-delayed-delivery", "lost-commit-reply", "lost-cancel-reply", "provider-restart", "receipt-retention", "without-host-storage", "scope", "canonical-digest-vectors", "stale-reference", "retry-skew-boundary", "cancel-consume-race", "host-restart-before-provider-commit", "stage-witness", "redaction", "command-strict-detail", "progress-replay", "selected-terminal", "cannot-remint-operation", "cancel-after-commit"} {
		if !strings.Contains(string(output), "--- PASS: TestAdhocConformance/"+name) {
			t.Fatalf("external ad hoc suite did not execute %s:\n%s", name, output)
		}
	}
	for _, name := range []string{"missing-context", "forged-attachment", "control-replay", "restart-and-lost-reply", "host-restart"} {
		if !strings.Contains(string(output), "--- PASS: TestAdhocReferenceLazyAttachmentConformance/"+name) {
			t.Fatalf("external attachment case did not execute %s:\n%s", name, output)
		}
	}
	if !strings.Contains(string(output), "--- PASS: TestAdhocProviderDependencyBoundary") {
		t.Fatalf("external dependency boundary was not executed:\n%s", output)
	}
	if !strings.Contains(string(output), "--- PASS: TestOutsideDecisionPublicContract/outside_decision_selection_read") {
		t.Fatalf("outside decision public suite not executed: %s", output)
	}
	if !strings.Contains(string(output), "--- PASS: TestResolvePoolOptionsWire") {
		t.Fatal("external pool options vectors did not run")
	}
	if !strings.Contains(string(output), "--- PASS: TestWorkflowStartStatePublicErrors") {
		t.Fatalf("public workflow-start failure codecs were not exercised: %s", output)
	}
	if strings.Contains(string(output), "--- SKIP:") {
		t.Fatalf("external suite skipped a case:\n%s", output)
	}
	t.Log("offline separate-module receipt, artifact and canonical JSON cases executed")
}
func TestFaultyExternalProvider(t *testing.T) {
	output, err := externalProvider(t, "duplicate")
	if err == nil || !strings.Contains(string(output), "committed admissions=") {
		t.Fatalf("faulty provider escaped conformance: %v\n%s", err, output)
	}
	t.Logf("ERROR: expected faulty-provider refusal:\n%s", output)
}

func TestExternalGuardedDispatchModeConformance(t *testing.T) {
	for _, tc := range []struct{ fault, want string }{
		{"lifecycle-v1", "provider must advertise guarded dispatch modes in lifecycle result v2"},
		{"lifecycle-mode-absent", "dispatch_lifecycle_contract response: INVALID_PARAMS"},
		{"lifecycle-mode-unknown", "dispatch_lifecycle_contract response: INVALID_PARAMS"},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			out, err := externalProvider(t, tc.fault)
			if err == nil || !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "reserve reached after malformed lifecycle negotiation") {
				t.Fatalf("external mode conformance did not refuse before reserve: %v\n%s", err, out)
			}
		})
	}
}

func TestFaultyExternalArtifactProvider(t *testing.T) {
	output, err := externalProvider(t, "artifact-version")
	if err == nil || !strings.Contains(string(output), "ARTIFACT_HOOK_VERSION_UNSUPPORTED") {
		t.Fatalf("bad advertised version escaped: %v\n%s", err, output)
	}
	t.Logf("ERROR: expected artifact-version refusal:\n%s", output)
}

func TestFaultyExternalSchedulerProvider(t *testing.T) {
	for _, p := range []struct{ fault, refusal string }{
		{"scheduler-stale", "stale acquisition did not return validated fencing evidence"},
		{"scheduler-rollback", "rollback changed successor"},
	} {
		t.Run(p.fault, func(t *testing.T) {
			output, err := externalProvider(t, p.fault)
			if err == nil || !strings.Contains(string(output), p.refusal) {
				t.Fatalf("faulty scheduler escaped conformance: %v\n%s", err, output)
			}
			t.Logf("ERROR: expected faulty-scheduler refusal:\n%s", output)
		})
	}
}

func TestResolvePoolOptionsWire(t *testing.T) {
	RunResolvePoolOptionsWire(t)
}

func TestExternalArtifactPublishOnlyConflict(t *testing.T) {
	output, err := externalProvider(t, "artifact-publish-only")
	if err == nil || !strings.Contains(string(output), "--- FAIL: TestConformance/artifact-protected-prepare") || !strings.Contains(string(output), "prepare must refuse before execution") {
		t.Fatalf("publish-only conflict escaped prepare check: %v\n%s", err, output)
	}
}

func TestExternalArtifactBlanketRefusal(t *testing.T) {
	output, err := externalProvider(t, "artifact-refuse-all")
	if err == nil || !strings.Contains(string(output), "--- FAIL: TestConformance/artifact-protected-prepare") || !strings.Contains(string(output), "eligible prepare refused") {
		t.Fatalf("blanket refusal escaped prepare check: %v\n%s", err, output)
	}
}
