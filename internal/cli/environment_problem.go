package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/environmentreport"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/plugin"
)

type runInspectionEnvironmentProblem struct {
	Source     string `json:"source,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	Attempt    uint64 `json:"attempt,omitempty"`
	Execution  string `json:"execution_id,omitempty"`
	Generation string `json:"generation,omitempty"`
	ProjectID  string `json:"project_id,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
	OccurredAt string `json:"occurred_at,omitempty"`
	Kind       string `json:"kind"`
	Detail     string `json:"detail"`
}

// inspectRunEnvironmentProblem reads a committed report from the selected
// provider. An unsupported provider contributes no section and no error. The
// local terminal reason is used only when the provider advertises the
// capability but has no committed row (for example a taskless ad hoc run).
func inspectRunEnvironmentProblem(ctx context.Context, root, dbPath, runID, terminalReason string) (*runInspectionEnvironmentProblem, error) {
	if !environmentReportRouterAvailable(root) {
		return nil, nil
	}
	router, cleanup, err := newOneShotDaemonRouter(root, "run inspect", daemonproto.MethodEnvironmentProblems)
	if err != nil {
		return nil, nil
	}
	defer cleanup()
	binding := router.Binding("daemon")
	if !environmentreport.NewReader(binding, root, "probe", func(string) error { return nil }, nil).Supported() {
		return nil, nil
	}
	invoke := func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		resp, err := router.RouteDaemon(ctx, &plugin.Request{
			Type:      plugin.TypeRequest,
			Method:    method,
			Params:    params,
			RequestID: uuid.NewString(),
		})
		if err != nil {
			return nil, err
		}
		return daemonproto.DecodeDaemonResponse(method, resp)
	}
	validate := func(surface string) error { return router.ValidateBindings(surface) }
	namespace, resolveErr := environmentProviderNamespace(ctx, invoke, root, dbPath, runID)
	if namespace == "" && resolveErr != nil {
		return nil, resolveErr
	}
	reader := environmentreport.NewReader(binding, canonicalEnvironmentRoot(root), namespace, validate, invoke)
	row, err := reader.Inspect(ctx, environmentreport.Inspection{RunID: runID})
	if errors.Is(err, environmentreport.ErrUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row != nil {
		detail := environmentreport.SafeDetail(row.Kind, row.Detail)
		return &runInspectionEnvironmentProblem{
			Source: row.Source, RunID: row.RunID, Attempt: row.Attempt,
			Execution: row.ExecutionID, Generation: row.Generation,
			ProjectID: row.ProjectID, TaskID: row.TaskID, OccurredAt: row.OccurredAt,
			Kind: row.Kind, Detail: detail,
		}, nil
	}
	if problem, ok := executor.EnvironmentProblemFromReason(terminalReason); ok {
		return &runInspectionEnvironmentProblem{
			RunID:  runID,
			Kind:   problem.Kind,
			Detail: environmentreport.SafeDetail(problem.Kind, problem.Detail),
		}, nil
	}
	return nil, nil
}

// environmentReportRouterAvailable avoids booting plugins for legacy
// host-only roots, while still honoring a test-injected one-shot router.
func environmentReportRouterAvailable(root string) bool {
	if _, err := os.Stat(filepath.Join(root, ".weft", "project-root")); err == nil {
		return true
	}
	return reflect.ValueOf(newOneShotDaemonRouter).Pointer() != reflect.ValueOf(newOneShotDaemonRouterImpl).Pointer()
}

func canonicalEnvironmentRoot(root string) string {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return resolved
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return root
}

func environmentProviderNamespace(ctx context.Context, invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error), root, dbPath, runID string) (string, error) {
	raw, err := invoke(ctx, daemonproto.MethodRunContract, nil)
	if err == nil {
		contract, decodeErr := daemonproto.DecodeRunContractResult(raw)
		if decodeErr == nil && contract.DedupNamespaceID != "" {
			return contract.DedupNamespaceID, nil
		}
		if decodeErr != nil {
			err = decodeErr
		} else {
			err = errors.New("environment report provider namespace unavailable")
		}
	}
	// Existing local stores retain the namespace in the owning host journal.
	if local := localEnvironmentNamespace(ctx, root, dbPath, runID); local != "" {
		return local, nil
	}
	return "", err
}

func localEnvironmentNamespace(ctx context.Context, root, dbPath, runID string) string {
	if dbPath != "" && runID != "" {
		if binding, ok, err := adhoclease.InspectEnvironmentProblemBinding(ctx, dbPath, runID); err == nil && ok && binding.ProviderNamespace != "" {
			return binding.ProviderNamespace
		}
		if binding, ok, err := admissionstore.InspectEnvironmentProblemBinding(ctx, dbPath, runID); err == nil && ok && binding.ProviderNamespace != "" {
			return binding.ProviderNamespace
		}
		if binding, ok, err := poolstore.InspectEnvironmentProblemBinding(ctx, dbPath, runID); err == nil && ok && binding.ProviderNamespace != "" {
			return binding.ProviderNamespace
		}
	}
	// A project worktree may keep its pool catalog in the main project store.
	if root != "" && runID != "" {
		canonical := canonicalEnvironmentRoot(root)
		if binding, ok, err := poolstore.ReadEnvironmentProblemBinding(ctx, canonical, runID); err == nil && ok && binding.ProviderNamespace != "" {
			return binding.ProviderNamespace
		}
	}
	return ""
}
