package pi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

const nativeVersion = "pi-session-v3"
const maxSessionBytes = 64 * 1024 * 1024

type sessionExecutor struct {
	cfg           executor.ExecutorConfig
	binary        string
	worker, skip  bool
	verbosity     coreexecutor.Verbosity
	timeout       time.Duration
	timeoutSource execproc.TimeoutSource
}

func newSessionExecutor(cfg executor.ExecutorConfig, binary string, worker, skip bool, verbosity coreexecutor.Verbosity) (executor.Executor, error) {
	cfg.Invocation = cfg.Invocation.Clone()
	if len(cfg.Options) != 0 {
		return nil, errors.New("pi invocation options are unsupported; use the verbatim model pattern")
	}
	if request := cfg.Invocation.Session; request != nil {
		if cfg.Model == "" || request.Principal == "" || request.PortabilityScope == "" || coreexecutor.ValidateRetainedSessionDirectory(request.SourceRoot, request.RunID, request.Directory) != nil {
			return nil, errors.New("native pi session requires model, principal, portability scope and retained directory")
		}
		if resume := request.Resume; resume != nil {
			engine := cfg.Name
			if engine == "" {
				engine = "pi"
			}
			if resume.Engine != engine || resume.AdapterVersion != nativeVersion || resume.Principal != request.Principal || resume.PortabilityScope != request.PortabilityScope || resume.SessionID == "" {
				return nil, &executor.SessionResumeError{Adapter: "pi", Reason: "incompatible native session binding"}
			}
		}
	}
	timeout := cfg.ExecutionTimeout
	return &sessionExecutor{cfg: cfg, binary: binary, worker: worker, skip: skip, verbosity: verbosity, timeout: timeout}, nil
}
func (e *sessionExecutor) Execute(ctx context.Context, workspace string, quest *executor.Quest) (<-chan executor.Event, error) {
	if !e.worker {
		if root, ok := quest.Context.Extra["root"].(string); ok && root != "" {
			workspace = root
		}
	}
	args := buildArgs(e.cfg.Model)
	stdin := true
	// buildSpec owns the single runner-tail append on this path, so non-worker
	// sessions hand it the body only.
	prompt := cliexec.BuildQuestPromptBody(quest)
	if e.worker {
		args = buildWorkerArgs(e.cfg.Model, e.skip)
		args = args[:len(args)-1]
		stdin = false
		prompt = ""
	}
	cli := &cliexec.CLIExecutor{AdapterKind: "pi", EnvAllowlist: e.cfg.EnvAllowlist, Binary: e.binary, Args: args, Stdin: stdin, Prompt: prompt, Timeout: e.timeout, TimeoutSource: e.timeoutSource, Verbosity: e.verbosity}
	if request := e.cfg.Invocation.Session; request != nil {
		path, err := prepareSession(request, workspace)
		if err != nil {
			return nil, err
		}
		cli.Args = append(cli.Args, "--session", path)
		cli.CollectedControls = func(result execproc.Result) ([]executor.Event, error) {
			if result.Class != execproc.Success {
				return nil, nil
			}
			if result.Err != nil {
				return nil, fmt.Errorf("native pi execution did not complete with a confirmed drain: %w", result.Err)
			}
			expected := ""
			if request.Resume != nil {
				expected = request.Resume.SessionID
			}
			id, reported, digest, err := inspectSession(path, workspace, expected)
			if err != nil {
				return nil, &executor.SessionResumeError{Adapter: "pi", Started: true, Reason: err.Error()}
			}
			settings, err := json.Marshal(struct {
				Args             []string
				Principal, Scope string
			}{cli.Args, request.Principal, request.PortabilityScope})
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(settings)
			engine := e.cfg.Name
			if engine == "" {
				engine = "pi"
			}
			return []executor.Event{executor.NativeSessionEvent{Session: coreexecutor.AffinitySession{Engine: engine, AdapterVersion: nativeVersion, SessionID: id, Locator: path, Digest: digest, Model: e.cfg.Model, Principal: request.Principal, PortabilityScope: request.PortabilityScope, SettingsDigest: hex.EncodeToString(sum[:])}, ReportedModel: reported}}, nil
		}
	}
	if e.worker {
		cli.Args = append(cli.Args, "--")
	}
	configureJSON(ctx, cli)
	return cli.Execute(ctx, workspace, quest)
}

// prepareSession refuses a resume locator outside the retained directory, then
// lets the shared helper recompute that directory from the trusted source root
// and RunID before any filesystem effect. Creation and the resume parent are
// walked descriptor-relative without following symlinks.
func prepareSession(request *executor.NativeSessionRequest, workspace string) (string, error) {
	refuse := func(err error) (string, error) {
		return "", &executor.SessionResumeError{Adapter: "pi", Reason: err.Error()}
	}
	if workspace == "" {
		return refuse(errors.New("native session requires explicit workspace"))
	}
	resume := request.Resume
	if resume != nil && filepath.Join(request.Directory, filepath.Base(resume.Locator)) != resume.Locator {
		return refuse(errors.New("session locator is outside retained directory"))
	}
	physicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return refuse(err)
	}
	rel, err := filepath.Rel(physicalWorkspace, request.Directory)
	if err != nil {
		return refuse(err)
	}
	if rel == "." || (!strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && rel != "..") {
		return refuse(errors.New("session directory must be outside workspace"))
	}
	directory, err := coreexecutor.OpenRetainedSessionDirectory(request.SourceRoot, request.RunID, request.Directory, resume == nil)
	if err != nil {
		return refuse(err)
	}
	defer func() { _ = directory.Close() }()
	if resume != nil {
		_, _, digest, inspectErr := inspectSession(resume.Locator, workspace, resume.SessionID)
		if inspectErr != nil {
			return refuse(inspectErr)
		}
		if resume.Digest != "" && resume.Digest != digest {
			return refuse(errors.New("session content differs from recorded digest"))
		}
		if err = directory.Verify(); err != nil {
			return refuse(err)
		}
		return resume.Locator, nil
	}
	path, err := directory.CreateFile(uuid.NewString() + ".jsonl")
	if err != nil {
		return refuse(err)
	}
	return path, nil
}

// File ownership metadata differs across platforms. Native sessions fail closed
// when the platform does not expose a numeric owner; legacy paths are unaffected.
func ownedByUser(info os.FileInfo) bool {
	return ownedByUID(info, os.Geteuid())
}

func ownedByUID(info os.FileInfo, euid int) bool {
	if euid < 0 {
		return false
	}
	value := reflect.ValueOf(info.Sys())
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return false
	}
	value = value.Elem()
	if value.Kind() != reflect.Struct {
		return false
	}
	uid := value.FieldByName("Uid")
	return uid.IsValid() && uid.CanUint() && uid.Uint() == uint64(euid)
}
func inspectSession(path, workspace, expected string) (string, string, string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", "", "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedByUser(info) || info.Size() > maxSessionBytes {
		return "", "", "", errors.New("session must be a bounded private owned regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", "", "", err
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return "", "", "", err
	}
	if !os.SameFile(info, opened) {
		return "", "", "", errors.New("session file changed while opening")
	}
	if info.Size() == 0 {
		return "", "", "", errors.New("session header missing")
	}
	var tail [1]byte
	n, readErr := file.ReadAt(tail[:], info.Size()-1)
	if readErr != nil || n != 1 || tail[0] != '\n' {
		return "", "", "", errors.New("unterminated session record")
	}
	hash := sha256.New()
	scanner := bufio.NewScanner(io.TeeReader(io.LimitReader(file, maxSessionBytes+1), hash))
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	if !scanner.Scan() {
		return "", "", "", errors.New("session header missing")
	}
	var header struct {
		Type               string
		Version            int
		ID, Timestamp, Cwd string
	}
	if err = json.Unmarshal(scanner.Bytes(), &header); err != nil {
		return "", "", "", err
	}
	canonical, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", "", "", err
	}
	if header.Type != "session" || header.Version != 3 || header.ID == "" || header.Cwd != canonical || (expected != "" && header.ID != expected) {
		return "", "", "", errors.New("session header identity, version or workspace mismatch")
	}
	if _, err = time.Parse(time.RFC3339Nano, header.Timestamp); err != nil {
		return "", "", "", errors.New("session timestamp invalid")
	}
	reported := ""
	for scanner.Scan() {
		var record struct{ Type, Provider, ModelID string }
		if err = json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return "", "", "", err
		}
		if record.Type == "session" || record.Type == "" {
			return "", "", "", errors.New("invalid session entry")
		}
		if record.Type == "model_change" {
			if record.Provider == "" || record.ModelID == "" {
				return "", "", "", errors.New("invalid model-change entry")
			}
			reported = record.Provider + "/" + record.ModelID
		}
	}
	if err = scanner.Err(); err != nil {
		return "", "", "", err
	}
	return header.ID, reported, hex.EncodeToString(hash.Sum(nil)), nil
}

var _ executor.Executor = (*sessionExecutor)(nil)
