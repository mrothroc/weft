package workflowstate_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestExternalModuleConformance(t *testing.T) {
	module := materializeExternalModule(t)
	format := exec.Command("gofmt", "-l", "fake_test.go")
	format.Dir = module
	if output, err := format.CombinedOutput(); err != nil || len(output) != 0 {
		t.Fatalf("external fake source must be gofmt-clean: %v\n%s", err, output)
	}

	output, err := externalGo(module, "0", "list", "-deps", "-test", ".")
	if err != nil {
		t.Fatalf("external module dependency listing failed: %v\n%s", err, output)
	}
	listed := make(map[string]bool)
	for _, line := range strings.Split(string(output), "\n") {
		listed[line] = true
		pkg := strings.TrimSpace(line)
		if strings.HasPrefix(pkg, "wefthq.dev/weft/") && pkg != "wefthq.dev/weft/sdlc-contract" && pkg != "wefthq.dev/weft/sdlc-contract/workflowstate" {
			t.Fatalf("external module imports forbidden package %q", pkg)
		}
	}
	for _, required := range []string{"wefthq.dev/weft/sdlc-contract/workflowstate", "example.org/workflowstate-conformance"} {
		if !listed[required] {
			t.Fatalf("external module dependency listing is missing required package %q:\n%s", required, output)
		}
	}
	t.Log("external fake formatting and dependency isolation verified")

	for _, broken := range []bool{false, true} {
		name, value := "passing", "0"
		if broken {
			name, value = "broken", "1"
		}
		t.Run(name, func(t *testing.T) {
			output, err := externalGo(module, value, "test", "-count=1", "-run", "^TestFakeConformance$", "-v", ".")
			if !broken {
				if err != nil {
					t.Fatalf("external module: %v\n%s", err, output)
				}
				if !strings.Contains(string(output), "--- PASS: TestFakeConformance (") || !strings.Contains(string(output), "--- PASS: TestFakeConformance/start-verified (") {
					t.Fatalf("external module did not execute passing conformance subtests, including start-verified:\n%s", output)
				}
				t.Log("passing fake executed TestFakeConformance and start-verified")
			} else {
				if err == nil || !strings.Contains(string(output), "case start-verified") {
					t.Fatalf("broken fake must fail naming start-verified: %v\n%s", err, output)
				}
				t.Log("broken fake failed naming case start-verified")
			}
		})
	}
}

func TestExternalModuleDependencyBrokenMode(t *testing.T) {
	module := materializeExternalModule(t)
	output, err := externalGo(module, "2", "test", "-count=1", "-run", "^TestFakeConformance$", "-v", ".")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 || !strings.Contains(string(output), "case dependency-entry-todo-service") {
		t.Fatalf("broken dependency replay must fail naming its case: %v\n%s", err, output)
	}
	t.Logf("external rc=%d; broken replay failed naming case dependency-entry-todo-service\n%s", exit.ExitCode(), output)
}

func materializeExternalModule(t *testing.T) string {
	t.Helper()
	// go test runs with this package's source directory as its working directory.
	contractRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	module := t.TempDir()
	moduleRoot, err := os.OpenRoot(module)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := moduleRoot.Close(); err != nil {
			t.Errorf("close external module root: %v", err)
		}
	}()
	for _, file := range []struct{ source, destination string }{
		{"go.mod.txt", "go.mod"},
		{"fake_test.go.txt", "fake_test.go"},
		{"observations.json", "observations.json"},
	} {
		body, err := os.ReadFile(filepath.Join("testdata", "externalmodule", file.source))
		if err != nil {
			t.Fatal(err)
		}
		if file.destination == "go.mod" {
			const marker = "{{SDLC_CONTRACT_ROOT}}"
			if strings.Count(string(body), marker) != 1 {
				t.Fatal("external module template must contain exactly one contract-root marker")
			}
			body = []byte(strings.Replace(string(body), marker, strconv.Quote(filepath.ToSlash(contractRoot)), 1))
		}
		destination, err := moduleRoot.OpenFile(file.destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := destination.Write(body)
		closeErr := destination.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			t.Fatal(err)
		}
	}
	return module
}

func externalGo(module, broken string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = module
	cmd.Env = append(os.Environ(), "GOWORK=off", "WORKFLOWSTATE_FAKE_BROKEN="+broken)
	return cmd.CombinedOutput()
}

func TestExternalModuleCompletionBrokenMode(t *testing.T) {
	module := materializeExternalModule(t)
	output, err := externalGo(module, "3", "test", "-count=1", "-run", "^TestFakeConformance$", "-v", ".")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 || !strings.Contains(string(output), "case complete-stock-claimed") {
		t.Fatalf("broken completion replay must fail naming its case: %v\n%s", err, output)
	}
	t.Logf("external rc=%d; broken completion replay failed naming complete-stock-claimed", exit.ExitCode())
}

func TestExternalModuleRecordedStateBrokenMode(t *testing.T) {
	module := materializeExternalModule(t)
	output, err := externalGo(module, "4", "test", "-count=1", "-run", "^TestFakeConformance$", "-v", ".")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 || !strings.Contains(string(output), "case complete-stock-claimed") {
		t.Fatalf("broken recorded-state replay must fail naming its case: %v\n%s", err, output)
	}
}
