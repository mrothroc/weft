package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

const nativeVersion = "codex-json-v1"

type sessionExecutor struct {
	cfg           executor.ExecutorConfig
	binary        string
	worker        bool
	verbosity     coreexecutor.Verbosity
	timeout       time.Duration
	timeoutSource execproc.TimeoutSource
}

func newSessionExecutor(cfg executor.ExecutorConfig, binary string, worker bool, verbosity coreexecutor.Verbosity) (executor.Executor, error) {
	cfg.Invocation = cfg.Invocation.Clone()
	cfg.Options = maps.Clone(cfg.Options)
	for key, value := range cfg.Options {
		if key != "effort" {
			return nil, fmt.Errorf("unsupported codex option %q", key)
		}
		switch value {
		case "none", "minimal", "low", "medium", "high", "xhigh":
		default:
			return nil, errors.New("unsupported codex effort")
		}
	}
	sandbox, err := resolveSandbox(cfg.Sandbox)
	if err != nil {
		return nil, err
	}
	cfg.Sandbox = sandbox
	if request := cfg.Invocation.Session; request != nil {
		if cfg.Model == "" || request.Principal == "" || request.PortabilityScope == "" {
			return nil, errors.New("native session requires resolved model, principal and portability scope")
		}
		if prior := request.Resume; prior != nil {
			if prior.SessionID == "" || strings.HasPrefix(prior.SessionID, "-") || strings.ContainsAny(prior.SessionID, "\x00\r\n") || prior.AdapterVersion != nativeVersion || prior.Engine != engineName(cfg) || prior.Principal != request.Principal || prior.PortabilityScope != request.PortabilityScope {
				return nil, &executor.SessionResumeError{Adapter: "codex", Reason: "incompatible native session binding"}
			}
		}
	}
	timeout := cfg.ExecutionTimeout
	return &sessionExecutor{cfg: cfg, binary: binary, worker: worker, verbosity: verbosity, timeout: timeout}, nil
}
func engineName(cfg executor.ExecutorConfig) string {
	if cfg.Name != "" {
		return cfg.Name
	}
	return "codex"
}
func (e *sessionExecutor) args(workspace string, overrides workspaceOverrides) codexArgs {
	request := e.cfg.Invocation.Session
	spec := codexArgs{
		sandbox: e.cfg.Sandbox, model: e.cfg.Model, effort: e.cfg.Options["effort"],
		json: request != nil, workspace: overrides,
	}
	if request != nil && request.Resume != nil {
		spec.resumeID = request.Resume.SessionID
	}
	if !e.worker {
		spec.workDir = workspace
	}
	return spec
}
func (e *sessionExecutor) Execute(ctx context.Context, workspace string, quest *executor.Quest) (<-chan executor.Event, error) {
	if !e.worker {
		if workspace == "" {
			workspace = e.cfg.WorkDir
		}
		if root, ok := quest.Context.Extra["root"].(string); ok && root != "" {
			workspace = root
		}
	}
	managed, err := resolveManagedWorkspace(ctx, workspace, e.cfg.Sandbox)
	if err != nil {
		return nil, err
	}
	options := e.args(workspace, managed.launchOverrides())
	args := buildCodexArgs(options)
	var collector *sessionCollector
	if request := e.cfg.Invocation.Session; request != nil {
		expected := ""
		if request.Resume != nil {
			expected = request.Resume.SessionID
		}
		collector = newSessionCollector(e.cfg.Model, expected)
	}
	controls := func(result execproc.Result) ([]executor.Event, error) {
		if collector == nil {
			return nil, nil
		}
		if collector.omittedCommands > 0 {
			recordOutputOmission(ctx, collector.omittedCommands)
		}
		if failure := coreexecutor.ProcessObservationFailure(result.Err); failure != nil {
			return nil, failure
		}
		if result.Class != execproc.Success {
			return nil, nil
		}
		if result.Err != nil {
			return nil, &coreexecutor.ExecutionFailureError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Message: fmt.Sprintf("native execution did not complete with a confirmed drain: %v", result.Err), InspectionRequired: true, Err: result.Err}
		}
		id, err := collector.observation()
		if err != nil {
			return nil, err
		}
		data, marshalErr := json.Marshal(struct {
			Args             []string
			Principal, Scope string
		}{args, e.cfg.Invocation.Session.Principal, e.cfg.Invocation.Session.PortabilityScope})
		if marshalErr != nil {
			return nil, marshalErr
		}
		sum := sha256.Sum256(data)
		return []executor.Event{executor.NativeSessionEvent{Session: coreexecutor.AffinitySession{Engine: engineName(e.cfg), AdapterVersion: nativeVersion, SessionID: id, Model: e.cfg.Model, Principal: e.cfg.Invocation.Session.Principal, PortabilityScope: e.cfg.Invocation.Session.PortabilityScope, SettingsDigest: hex.EncodeToString(sum[:])}, ReportedModel: collector.reportedModel}}, nil
	}
	if e.worker {
		cli := &cliexec.CLIExecutor{AdapterKind: "codex", EnvAllowlist: e.cfg.EnvAllowlist, Binary: e.binary, CheckBinary: checkCodexBinary, Args: args, Stdin: true, Verbosity: e.verbosity, Timeout: e.timeout, TimeoutSource: e.timeoutSource}
		if collector != nil {
			cli.StdoutTransform = collector.transform
			cli.CollectedControls = controls
		}
		return cli.Execute(ctx, workspace, quest)
	}
	inv := cliexec.Invocation{AdapterKind: "codex", EnvAllowlist: e.cfg.EnvAllowlist, Binary: e.binary, CheckBinary: checkCodexBinary, Args: args, Dir: workspace, Stdin: strings.NewReader(cliexec.BuildQuestPrompt(quest)), Timeout: e.timeout, TimeoutSource: e.timeoutSource, TaskToken: quest.Credentials.TaskToken}
	if collector != nil {
		inv.StdoutTransform = collector.transform
	}
	inv, release := prepareInProcess(ctx, inv, options, managed)
	defer release()
	result := cliexec.Run(ctx, inv)
	diagnostic := cliexec.NewDiagnostic("codex", e.binary)
	ch := make(chan executor.Event, 2)
	defer close(ch)
	if failure, ok := cliexec.ProcessObservationEvent(quest.Task.ID, diagnostic.Identity, result); ok {
		ch <- failure
		return ch, nil
	}
	if failed, ok := codexEnvironmentProblemFailure(quest.Task.ID, result); ok {
		ch <- failed
		return ch, nil
	}
	if collector != nil {
		events, err := controls(result)
		if err != nil {
			ch <- executor.FailedEvent{Err: err, Action: executor.ActionFailed, TaskID: quest.Task.ID, Reason: diagnostic.Error(err).Error(), AttemptCount: 1, Evidence: cliexec.BuildEvidence(result, diagnostic.Identity)}
			return ch, nil
		}
		for _, ev := range events {
			ch <- ev
		}
	}
	terminal := NewCodexExecutor(CodexConfig{BinaryPath: e.binary, Timeout: e.timeout}).eventFromResult(quest.Task.ID, result)
	if failure, ok := terminal.(executor.FailedEvent); ok && len(failure.Evidence) == 0 {
		failure.Evidence = cliexec.BuildEvidence(result, diagnostic.Identity)
		terminal = failure
	}
	ch <- terminal
	return ch, nil
}

func recordOutputOmission(ctx context.Context, count uint64) {
	const kind = "native_stdout_omission"
	note := struct {
		Engine     string `json:"engine"`
		EventType  string `json:"event_type"`
		ItemType   string `json:"item_type"`
		Field      string `json:"field"`
		Count      uint64 `json:"count"`
		LimitBytes int    `json:"limit_bytes"`
	}{
		Engine: "codex", EventType: "item.completed", ItemType: "command_execution",
		Field: "aggregated_output", Count: count, LimitBytes: maxSessionLine,
	}
	payload, _ := json.Marshal(note)
	if !coreexecutor.PublishEngineDiagnostic(ctx, kind, payload) {
		slog.InfoContext(ctx, "native stdout field omitted", "kind", kind, "observation", note)
	}
}
