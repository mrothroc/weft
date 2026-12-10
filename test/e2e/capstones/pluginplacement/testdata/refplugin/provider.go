//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

const (
	placementComponent = "placement"
	placementName      = "ref-edge"
	dedupNamespace     = "ref-edge-namespace-v1"
	// StateFile is read by the capstone; its schema is the Ledger type below.
	stateFile = "state.json"
	errorLog  = "errors.log"
	lockFile  = "ledger.lock"
	jobMode   = "job"
)

// Ledger is the provider's durable record. Each CLI invocation starts a fresh
// plugin process, so everything the provider must remember lives on disk.
type Ledger struct {
	Runs map[string]*Run `json:"runs"` // keyed by admission key
}

// Run is one accepted admission and every effect the provider took for it.
type Run struct {
	RequestDigest string                                      `json:"request_digest"`
	Request       json.RawMessage                             `json:"request"`
	Accepted      daemonproto.EnqueueResult                   `json:"accepted"`
	Enqueues      int                                         `json:"enqueues"`
	Uploads       int                                         `json:"uploads"`
	Upload        *daemonproto.WorkspaceUploadReceipt         `json:"upload,omitempty"`
	Acquisitions  []executor.RunBinding                       `json:"acquisitions"`
	Launches      int                                         `json:"launches"`
	States        []string                                    `json:"states"`
	Reports       []string                                    `json:"reports"`
	RunError      string                                      `json:"run_error,omitempty"`
	Terminal      *daemonproto.PlacementTerminalReceiptResult `json:"terminal,omitempty"`
	TerminalReads int                                         `json:"terminal_reads"`
	// UploadReturnedAt is written before the upload call returns and before the
	// detached job exists; LaunchedAt and TerminalAt are written by the job.
	UploadReturnedAt time.Time `json:"upload_returned_at"`
	LaunchedAt       time.Time `json:"launched_at"`
	TerminalAt       time.Time `json:"terminal_at"`
	JobPID           int       `json:"job_pid"`
}

type provider struct {
	mu   sync.Mutex
	dir  string
	root *os.Root
}

func newProvider() (*provider, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(filepath.Dir(filepath.Dir(exe)), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &provider{dir: dir, root: root}, nil
}

func (p *provider) register(registry *pluginserver.Registry) {
	registry.Register(placementComponent, daemonproto.MethodPlacementProviderContract, p.journal(daemonproto.MethodPlacementProviderContract, p.contract))
	registry.Register(placementComponent, daemonproto.MethodEnqueue, p.journal(daemonproto.MethodEnqueue, p.enqueue))
	registry.Register(placementComponent, daemonproto.MethodPlacementUploadWorkspace, p.journal(daemonproto.MethodPlacementUploadWorkspace, p.upload))
	registry.Register(placementComponent, daemonproto.MethodPlacementTerminalReceipt, p.journal(daemonproto.MethodPlacementTerminalReceipt, p.terminal))
}

// journal appends each refused call to errors.log, which the capstone prints on
// failure: the host deliberately does not echo provider error text.
func (p *provider) journal(method string, handler pluginserver.MethodHandler) pluginserver.MethodHandler {
	return func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		out, err := handler(ctx, raw)
		if err != nil {
			if f, openErr := p.root.OpenFile(errorLog, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); openErr == nil {
				_, _ = fmt.Fprintf(f, "%s: %v\n", method, err)
				_ = f.Close()
			}
		}
		return out, err
	}
}

func descriptor() daemonproto.PlacementProviderContractResult {
	return daemonproto.PlacementProviderContractResult{
		Placement: placementName, Contract: daemonproto.PlacementProviderContractV1,
		RunContractVersion: daemonproto.RunContractVersion, WorkerRunContractVersion: daemonproto.WorkerRunContractVersion,
		ExecutionSettingsVersion: executor.ExecutionSettingsVersion, RunStateVersion: 1, DelegatedGatesVersion: 1,
		ManagedWorkspace: true, DedupNamespaceID: dedupNamespace,
		ExecutorDefaults: executor.ExecutionSettingsSnapshot{"codex": {Adapter: "codex"}},
	}
}

func (p *provider) contract(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	params, err := daemonproto.DecodePlacementProviderContractParams(raw)
	if err != nil {
		return nil, err
	}
	if params.Placement != placementName {
		return nil, fmt.Errorf("refplugin provides only %q", placementName)
	}
	return json.Marshal(descriptor())
}

func (p *provider) enqueue(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	params, request, err := daemonproto.DecodePlacementEnqueueParams(raw, descriptor())
	if err != nil {
		return nil, err
	}
	unlock, err := p.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	ledger, err := p.load()
	if err != nil {
		return nil, err
	}
	run := ledger.Runs[request.AdmissionKey]
	if run != nil {
		// Exact-key replay returns the original acceptance; a changed request
		// under the same key is a conflict, never a second admission.
		if run.RequestDigest != params.RequestDigest {
			return nil, errors.New("admission key reused for a different request")
		}
	} else {
		run = &Run{RequestDigest: params.RequestDigest, Request: raw, Accepted: daemonproto.EnqueueResult{
			RunContractVersion: daemonproto.RunContractVersion, RunAdmission: request.Run, AdmissionKey: request.AdmissionKey,
			DedupNamespaceID: dedupNamespace, Status: "accepted",
		}}
		ledger.Runs[request.AdmissionKey] = run
	}
	run.Enqueues++
	if err := p.save(ledger); err != nil {
		return nil, err
	}
	return json.Marshal(run.Accepted)
}

// upload records the staged source and returns. The run starts afterwards in a
// detached job process, because the plugin process ends with its CLI call; the
// host learns the outcome only through placement_terminal_receipt.
func (p *provider) upload(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	unlock, err := p.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	ledger, err := p.load()
	if err != nil {
		return nil, err
	}
	var probe daemonproto.WorkspaceUploadRequest
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, err
	}
	run := ledger.Runs[probe.AdmissionKey]
	if run == nil {
		return nil, errors.New("upload for an unknown admission")
	}
	params, request, err := daemonproto.DecodePlacementEnqueueParams(run.Request, descriptor())
	if err != nil {
		return nil, err
	}
	upload, err := daemonproto.DecodeWorkspaceUploadRequest(raw, run.Accepted, request, params.RequestDigest, probe.SourceRef)
	if err != nil {
		return nil, err
	}
	run.Uploads++
	if run.Upload == nil {
		run.Upload = &daemonproto.WorkspaceUploadReceipt{WorkspaceUploadRequest: upload, WorkspaceUploadResult: daemonproto.WorkspaceUploadResult{
			ArtifactURI: "ref-edge/" + request.Run.RunID, SHA256: artifactDigest(upload),
		}}
		run.UploadReturnedAt = time.Now().UTC()
		if err := p.save(ledger); err != nil {
			return nil, err
		}
		// The job blocks on this lock until the call has recorded its return.
		if run.JobPID, err = p.startJob(probe.AdmissionKey); err != nil {
			return nil, err
		}
		if err := p.save(ledger); err != nil {
			return nil, err
		}
	} else if err := p.save(ledger); err != nil {
		return nil, err
	}
	return json.Marshal(run.Upload)
}

// artifactDigest names the staged source: the frozen commit for this run.
func artifactDigest(upload daemonproto.WorkspaceUploadRequest) string {
	sum := sha256.Sum256([]byte(upload.SourceRoot + "\x00" + upload.SourceRef + "\x00" + upload.RunAdmission.RunID))
	return hex.EncodeToString(sum[:])
}

func (p *provider) terminal(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	unlock, err := p.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	ledger, err := p.load()
	if err != nil {
		return nil, err
	}
	var probe daemonproto.PlacementTerminalReceiptParams
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, err
	}
	run := ledger.Runs[probe.AdmissionKey]
	if run == nil {
		return nil, errors.New("terminal read for an unknown admission")
	}
	expected := daemonproto.PlacementTerminalReceiptParams{RunAdmission: run.Accepted.RunAdmission, AdmissionKey: run.Accepted.AdmissionKey, DedupNamespaceID: run.Accepted.DedupNamespaceID}
	params, err := daemonproto.DecodePlacementTerminalReceiptParams(raw, expected)
	if err != nil {
		return nil, err
	}
	run.TerminalReads++
	if err := p.save(ledger); err != nil {
		return nil, err
	}
	if run.Terminal == nil {
		return json.Marshal(daemonproto.PlacementTerminalReceiptResult{PlacementTerminalReceiptParams: params})
	}
	return json.Marshal(run.Terminal)
}

// lock serializes ledger access across the plugin and its job processes.
func (p *provider) lock() (func(), error) {
	p.mu.Lock()
	f, err := p.root.OpenFile(lockFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	fd := int(f.Fd())
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		_ = f.Close()
		p.mu.Unlock()
		return nil, err
	}
	return func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = f.Close()
		p.mu.Unlock()
	}, nil
}

// update applies fn to one run under the ledger lock.
func (p *provider) update(key string, fn func(*Run)) error {
	unlock, err := p.lock()
	if err != nil {
		return err
	}
	defer unlock()
	ledger, err := p.load()
	if err != nil {
		return err
	}
	run := ledger.Runs[key]
	if run == nil {
		return errors.New("unknown admission")
	}
	fn(run)
	return p.save(ledger)
}

// startJob launches this binary in job mode in its own session, so it outlives
// the plugin process. Its output goes to a per-run log in the state directory.
func (p *provider) startJob(key string) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	sum := sha256.Sum256([]byte(key))
	log, err := p.root.OpenFile("job-"+hex.EncodeToString(sum[:8])+".log", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() { _ = log.Close() }()
	cmd := exec.Command(exe, jobMode, key)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	return pid, nil
}

func (p *provider) load() (*Ledger, error) {
	ledger := &Ledger{Runs: map[string]*Run{}}
	data, err := p.root.ReadFile(stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, ledger); err != nil {
		return nil, err
	}
	if ledger.Runs == nil {
		ledger.Runs = map[string]*Run{}
	}
	return ledger, nil
}

func (p *provider) save(ledger *Ledger) error {
	data, err := json.MarshalIndent(ledger, "", " ")
	if err != nil {
		return err
	}
	if err := p.root.WriteFile(stateFile+".tmp", data, 0o600); err != nil {
		return err
	}
	return p.root.Rename(stateFile+".tmp", stateFile)
}
