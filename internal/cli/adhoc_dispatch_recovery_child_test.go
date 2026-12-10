//go:build darwin || linux

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestAdhocDispatchRecoveryChild is a re-exec helper for the private WAL
// overlay. It runs the registered foreground ad hoc dispatch against a
// parent-seeded project root. The overlay pauses at the actual-use eligibility
// read in admissionstore/bootstrapAdhocAuthority so a peer can hold the WAL
// recovery locks. It never substitutes a SQLite result.
func TestAdhocDispatchRecoveryChild(t *testing.T) {
	root := os.Getenv("GO_WEFT_DISPATCH_ROOT")
	if root == "" {
		return
	}
	engine := &cliFixtureEngine{}
	gates := &cliFixtureGate{}
	adhoc := &dispatch.AdhocDeps{
		RuntimeInputs: runtimepath.Capture(),
		Capabilities:  runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()},
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
		LeaseTiming:   &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second},
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	installCLIFixtureTool(t, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc, ProcessResolver: resolver})
	tasksDispatchCmd.SetOut(os.Stdout)
	tasksDispatchCmd.SetErr(os.Stderr)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "recovery race", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	err = tasksDispatchCmd.Execute()
	adhocDispatchRecoveryTrace(err)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %s\n", err)
		os.Exit(2)
	}
	os.Exit(0)
}

// adhocDispatchRecoveryTrace records the refusal cause and the SQLite leaf's Go
// construction stack. The private SQLite overlay attaches EnrollmentSite() to
// the driver error, so the stack names enrollmentEligibleQuery and
// bootstrapAdhocAuthority without relying on enrollment-only CLI tracers.
func adhocDispatchRecoveryTrace(err error) {
	path := os.Getenv("GO_WEFT_ENROLL_CAUSE_TRACE")
	if path == "" || err == nil {
		return
	}
	var b strings.Builder
	if _, writeErr := fmt.Fprintf(&b, "error: %v\n", err); writeErr != nil {
		panic(writeErr)
	}
	var site interface{ EnrollmentSite() string }
	if errors.As(err, &site) {
		if _, writeErr := fmt.Fprintf(&b, "leaf-site: %s\n", site.EnrollmentSite()); writeErr != nil {
			panic(writeErr)
		}
	}
	var code interface{ Code() int }
	if errors.As(err, &code) {
		if _, writeErr := fmt.Fprintf(&b, "sqlite: %d\n", code.Code()); writeErr != nil {
			panic(writeErr)
		}
	}
	root, openErr := os.OpenRoot(filepath.Dir(path))
	if openErr != nil {
		panic(openErr)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			panic(closeErr)
		}
	}()
	if writeErr := root.WriteFile(filepath.Base(path), []byte(b.String()), 0600); writeErr != nil {
		panic(writeErr)
	}
}
