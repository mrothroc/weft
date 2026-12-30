//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

func TestTerminalPhaseRoundTripsDelayedCompleteWithoutRetainedBinding(t *testing.T) {
	testTerminalProvider(t, false)
}

func TestTerminalPhaseBoundedByLeaseAndParentDeadline(t *testing.T) {
	testTerminalProvider(t, true)
}

func testTerminalProvider(t *testing.T, stall bool) {
	// Cobra forwards Execute to the root when the shared command has a parent.
	cmd := cli.NewDispatchForTest(testaccess.New())
	out := clifixture.PrepareCommand(t, cmd)
	root, a, deps := clifixture.SetupWorkflow(t, &cliFixtureEngine{}, &clifixture.Gate{})
	scope := daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "ns", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}
	provider := adhocpolicy.New(scope, func(_ context.Context, p daemonproto.AdhocEffectParams) (string, error) {
		switch p.Operation.Kind {
		case "reserve":
			return "reserved", nil
		case "complete", "fail":
			return "closing", nil
		case "release":
			return "closed", nil
		}
		return "active", nil
	})
	a.TaskOwner = "fixture"
	a.ReferenceBootstrap = func(ctx context.Context, s *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return s.ReferenceBootstrap(ctx, a.TaskOwner)
	}
	var calls []string
	var start time.Time
	a.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskAdhocApply {
			p, err := daemonproto.DecodeAdhocEffectRequest(method, raw)
			if err != nil {
				return nil, err
			}
			kind := p.Operation.Kind
			if kind == "state" && bytes.Contains(p.Operation.Command, []byte(`"done"`)) {
				start = time.Now()
			}
			if !start.IsZero() && (kind == "state" || kind == "progress" || kind == "complete" || kind == "fail") {
				calls = append(calls, kind)
				deadline, ok := ctx.Deadline()
				t.Logf("%s remaining %s", kind, time.Until(deadline))
				if !ok || time.Until(deadline) > 5*time.Second {
					t.Errorf("unbounded %s", kind)
				}
				if stall {
					if kind == "complete" {
						<-ctx.Done()
						return nil, ctx.Err()
					}
				} else {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(2 * time.Second):
					}
				}
			}
		}
		return provider.Call(ctx, method, raw)
	}
	policy := clifixture.DiagnosticPolicy{}
	deps.DispatchDeps = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}
	deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}
	deps.WorkflowStartStateResolver = policy
	installCLIFixtureTool(t, deps)
	cmd.SetContext(execproc.WithProcessIdentityProbe(t.Context(), clifixture.DirtyResultProbe{}))
	cmd.SetArgs([]string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "cli-fixture", "--root", root, "--output-format", "json"})
	t.Setenv("WEFT_LOG_LEVEL", "")
	logfile, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = logfile
	defer func() {
		os.Stderr = previous
		if closeErr := logfile.Close(); closeErr != nil {
			t.Errorf("close captured stderr: %v", closeErr)
		}
	}()
	err = cmd.Execute()
	os.Stderr = previous
	logs, readErr := os.ReadFile(logfile.Name())
	if readErr != nil || bytes.Count(logs, []byte("terminal write")) != 3 || bytes.Count(logs, []byte("gap_us=")) != 2 || bytes.Count(logs, []byte("transport_us=")) != 3 || !bytes.Contains(logs, []byte("elapsed_us=")) {
		t.Errorf("terminal timing logs=%s err=%v", logs, readErr)
	}
	if strings.Join(calls, ",") != "state,progress,complete" || !json.Valid(out.Bytes()) {
		t.Fatalf("calls=%v err=%v output=%s", calls, err, out)
	}
	db, e := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close binding database: %v", closeErr)
		}
	}()
	var id, phase string
	var absent bool
	if e = db.QueryRow("SELECT binding_id,phase,guard_absent FROM adhoc_task_bindings JOIN adhoc_binding_epochs USING(binding_id)").Scan(&id, &phase, &absent); e != nil {
		t.Fatal(e)
	}
	if stall {
		var exit *cli.DispatchExitError
		if !errors.As(err, &exit) || exit.Code != 8 || phase == "closed" || absent || !strings.Contains(out.String(), "recover-binding "+id) || !strings.Contains(out.String(), "--expected-record") {
			t.Fatalf("missing recovery: %v %s", err, out)
		}
	} else if err != nil || phase != "closed" || !absent || time.Since(start) < 6*time.Second || strings.Contains(out.String(), "recover-binding") || !strings.Contains(out.String(), `"completed"`) {
		t.Fatalf("phase=%s absent=%v err=%v output=%s", phase, absent, err, out)
	}
}
