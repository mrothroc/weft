package pluginserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	verifygate "wefthq.dev/weft/plugins/weft-local/gates/verification"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

type landVerification struct{ plugin *weftlocal.Plugin }

func (l landVerification) register(r *Registry) {
	r.Register("gates", wire.MethodLandVerificationReceipt, bridgeHandlerErrors(l.verifyReceipt))
	register := func(method string, handler func(context.Context, wire.LandVerificationRequest) (any, error)) {
		r.Register("gates", method, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			req, err := wire.DecodeLandVerificationRequest(raw)
			if err != nil {
				return nil, err
			}
			if !l.authorized(req) {
				return nil, wire.Error(transport.ProtocolCodeUnauthorized, "landing verification requires the project operator")
			}
			result, err := handler(ctx, req)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		}))
	}
	register(wire.MethodLandVerificationPlan, func(ctx context.Context, req wire.LandVerificationRequest) (any, error) {
		plan, _, err := l.plan(ctx, req)
		if err != nil {
			return nil, err
		}
		err = l.withRecord(ctx, req, func(root *os.Root, name, dir string) error {
			return writeVerifierRecord(root, name, "planned")
		})
		return plan, err
	})
	register(wire.MethodLandVerificationStatus, func(ctx context.Context, req wire.LandVerificationRequest) (any, error) {
		drained := false
		err := l.withRecord(ctx, req, func(root *os.Root, name, dir string) error {
			record, err := root.ReadFile(name)
			if err != nil {
				return err
			}
			switch string(record) {
			case "planned":
				// Exclude a delayed evaluation before claiming absence.
				if err = writeVerifierRecord(root, name, "drained"); err != nil {
					return err
				}
				drained = true
			case "drained":
				drained = true
			}
			return nil
		})
		return wire.LandVerificationStatus{OperationID: req.Prepared.OperationID, Drained: &drained}, err
	})
}

func (l landVerification) authorized(req wire.LandVerificationRequest) bool {
	_, ok := localOperatorPrincipal()
	root, err := filepath.EvalSymlinks(l.plugin.DaemonCapabilities().ProjectRoot())
	return ok && err == nil && root == req.Prepared.Scope.Project
}

func (l landVerification) plan(ctx context.Context, req wire.LandVerificationRequest) (wire.LandVerificationPlan, verifygate.Policy, error) {
	var plan wire.LandVerificationPlan
	var policy verifygate.Policy
	p := req.Prepared
	if err := l.checkCandidate(ctx, p); err != nil {
		return plan, policy, err
	}
	file, err := process.LoadProjectWorkflowFile(p.VerificationRoot)
	if err != nil {
		return plan, policy, err
	}
	var data []byte
	var definition *process.ProcessDefinition
	source := "provider fallback"
	if file != nil {
		data, definition = file.Data, file.Definition
		source = ".weft/process.yaml"
		if rel, relErr := filepath.Rel(p.VerificationRoot, file.Path); relErr == nil {
			source = filepath.ToSlash(rel)
		}
		if req.Workflow != "" && req.Workflow != "true" && req.Workflow != "false" && req.Workflow != definition.Name {
			return plan, policy, errors.New("configured workflow conflicts with the prepared project workflow")
		}
	} else {
		data = []byte(req.Fallback)
		if len(data) == 0 {
			return plan, policy, errors.New("the selected provider has no fallback workflow")
		}
		definition, err = process.ParseAndValidate(data, "selected provider workflow")
		if err != nil {
			return plan, policy, err
		}
	}
	if _, err = process.ValidateGateInventory(definition, []process.GateInventory{{Source: "project provider inventory", Names: req.Gates}}); err != nil {
		return plan, policy, err
	}
	for _, binding := range definition.GateBindings {
		if binding.Gate == gatecatalog.Verification {
			policy, err = verifygate.LoadBoundPolicy(ctx, p.VerificationRoot, p.CandidateOID)
			if err != nil {
				return plan, policy, err
			}
			policyData, err := json.Marshal(policy)
			if err != nil {
				return plan, policy, err
			}
			digest := sha256.New()
			digest.Write(data)
			digest.Write([]byte{0})
			digest.Write([]byte(binding.Gate))
			digest.Write([]byte{0})
			digest.Write(policyData)
			return wire.LandVerificationPlan{OperationID: p.OperationID, CandidateOID: p.CandidateOID,
				TreeOID: p.CandidateTreeOID, Digest: fmt.Sprintf("%x", digest.Sum(nil)), Gate: binding.Gate}, policy, nil
		}
	}
	return plan, policy, fmt.Errorf("workflow %q (%s) has no %s gate binding; commit a .weft/process.yaml whose workflow binds the %q gate, or install a patterns provider that publishes a %q workflow with one", definition.Name, source, gatecatalog.Verification, gatecatalog.Verification, "default")
}

func (l landVerification) checkCandidate(ctx context.Context, p wire.GitLandPrepareResponse) error {
	refusal := func() error {
		return &transport.ProtocolError{Code: transport.ProtocolCodeConflict,
			Message: "the verification checkout differs from the prepared candidate", Details: map[string]any{"error_kind": string(wire.GitLandCandidateChanged)}}
	}
	root, err := l.plugin.DaemonCapabilities().ResolveGateRoot(p.VerificationRoot)
	if err != nil || root != p.VerificationRoot || root == p.Scope.Project {
		return refusal()
	}
	marker, err := os.Lstat(filepath.Join(root, ".git"))
	if err != nil || !marker.Mode().IsRegular() {
		return refusal()
	}
	common, err := executor.WorktreeCommonDirectory(ctx, p.Scope.Project)
	if err != nil {
		return refusal()
	}
	actual, err := executor.WorktreeCommonDirectory(ctx, root)
	if err != nil || common != actual {
		return refusal()
	}
	// A clean status can still refresh the candidate's index unless optional locks are disabled.
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	env = append(env, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	gitRead := func(args ...string) execproc.Result {
		return execproc.Run(ctx, execproc.Spec{Binary: "git", Dir: root,
			Args: append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}, args...),
			Env:  env, ReplaceEnv: true,
			Timeout: 5 * time.Second, WaitDelay: execproc.CLIWaitDelay})
	}
	checks := []struct {
		argv     []string
		expected string
	}{
		{[]string{"rev-parse", "--verify", "HEAD"}, p.CandidateOID},
		{[]string{"rev-parse", "--verify", "HEAD^{tree}"}, p.CandidateTreeOID},
		{[]string{"status", "--porcelain=v1", "--untracked-files=no"}, ""},
	}
	for _, check := range checks {
		result := gitRead(check.argv...)
		if result.Err != nil || strings.TrimSpace(result.Stdout) != check.expected {
			return refusal()
		}
	}
	branch := gitRead("symbolic-ref", "-q", "HEAD")
	if branch.Class != execproc.ExitError || branch.ExitCode != 1 {
		return refusal()
	}
	return nil
}

func (l landVerification) evaluate(ctx context.Context, name string, raw json.RawMessage) (json.RawMessage, error) {
	evidence, err := wire.DecodeLandVerificationEvidence(raw)
	if err != nil {
		return nil, err
	}
	req := evidence.Landing
	if !l.authorized(req) {
		return nil, wire.Error(transport.ProtocolCodeUnauthorized, "landing verification requires the project operator")
	}
	if name != gatecatalog.Verification {
		return nil, malformedGateEvidence(errors.New("landing evidence requires the verification gate"))
	}
	var result gateEvaluateResponse
	err = l.withRecord(ctx, req, func(root *os.Root, record, dir string) error {
		state, err := root.ReadFile(record)
		if err != nil || string(state) != "planned" {
			return errors.New("verification plan is unavailable or already used")
		}
		plan, policy, err := l.plan(ctx, req)
		if err != nil {
			return err
		}
		if plan.Digest != evidence.Digest {
			return errors.New("verification policy changed after planning")
		}
		scratch, err := os.MkdirTemp(dir, "verify-")
		if err != nil {
			return err
		}
		if err = writeVerifierRecord(root, record, "entered"); err != nil {
			_ = os.RemoveAll(scratch)
			return err
		}
		run, cancel := context.WithTimeout(ctx, 8*time.Minute)
		defer cancel()
		run = executor.WithAttemptDrain(run)
		drain := executor.AttemptDrainFromContext(run)
		run = execproc.WithProcessEvidenceCollector(run, drain)
		run = execproc.WithProcessIdentityProbe(run, procidentity.ExecutionProbe{})
		env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + scratch, "TMPDIR=" + scratch, "GOCACHE=" + filepath.Join(scratch, "go-cache"),
			"GOPATH=" + filepath.Join(scratch, "go"), "XDG_CACHE_HOME=" + scratch, "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "TZ=UTC"}
		evaluation, runErr := runtimegates.NewVerificationGateRunner(req.Prepared.VerificationRoot).
			CheckLanding(run, req.Prepared.ExpectedTargetOID, env, policy)
		if drain.Unknown() || executor.ProcessObservationFailure(runErr) != nil {
			for _, evidence := range drain.Snapshot().Evidence {
				if evidence.Reason != "" && !evidence.DrainKnown {
					return fmt.Errorf("verification process drain is unconfirmed: %s", evidence.Reason)
				}
			}
			return errors.New("verification process drain is unconfirmed")
		}
		if err = os.RemoveAll(scratch); err != nil {
			return err
		}
		if err = writeVerifierRecord(root, record, "drained"); err != nil {
			return err
		}
		if runErr != nil {
			return runErr
		}
		if err = l.checkCandidate(ctx, req.Prepared); err != nil {
			return err
		}
		result = gateEvaluateResponse{Passed: evaluation.CheckSucceeded, GateName: name, GateType: "deterministic",
			NotApplicable: evaluation.NotApplicable, Violations: json.RawMessage("[]")}
		switch {
		case evaluation.NotApplicable:
			result.Reason = "no verification commands apply to the prepared tree"
		case evaluation.DirectFailure:
			result.Reason = "verification command failed on the rebased tree"
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

func (l landVerification) withRecord(ctx context.Context, req wire.LandVerificationRequest,
	use func(*os.Root, string, string) error) (err error) {
	inputs := l.plugin.RuntimeInputs()
	project := req.Prepared.Scope.Project
	ctx, finish, err := maintenance.StartHost(ctx, project, "land-verification", inputs)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	layout, err := inputs.ResolveForProject(ctx, project)
	if err != nil {
		return err
	}
	dir := filepath.Join(layout.Landing(), "verification")
	if err = runtimepath.EnsurePrivateDirectory(dir); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	raw, err := json.Marshal(req.Prepared)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%x", sha256.Sum256(raw))
	unlock, err := maintenance.LockCoordinatorFile(ctx, root, name+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	return use(root, name, dir)
}

func writeVerifierRecord(root *os.Root, name, state string) error {
	// The per-operation lock owns this temporary name and its replacement.
	if state == "planned" {
		if _, err := root.Stat(name); !errors.Is(err, os.ErrNotExist) {
			return errors.New("verification operation already has a record")
		}
	}
	file, err := root.OpenFile(name+".tmp", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(name + ".tmp") }()
	_, err = file.WriteString(state)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = root.Rename(name+".tmp", name); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
