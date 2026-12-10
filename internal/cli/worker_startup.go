package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type startupKey struct{}
type headlessStartup struct {
	control, status *os.File
	attempt         string
	deadline        time.Time
	ctx             context.Context
	cancel          context.CancelCauseFunc
	decision        chan error
	committed       atomic.Bool
	statusMu        sync.Mutex
}

var activeHeadlessStartup *headlessStartup

func isHeadlessStartupInvocation(resolved commandResolution) bool {
	if resolved.err != nil || resolved.cmd != workerStartCmd {
		return false
	}
	flags := startupFlags(resolved.cmd, "headless-startup", nil)
	return flags.Parse(resolved.remaining) == nil && flags.Changed(flagHeadlessWorkerID)
}
func consumeHeadlessStartup() (*headlessStartup, error) {
	r, err := consumeCaptureFile(3, false)
	if err != nil {
		return nil, err
	}
	w, err := consumeCaptureFile(4, true)
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	fail := func(err error) (*headlessStartup, error) { _ = r.Close(); _ = w.Close(); return nil, err }
	reader := bufio.NewReaderSize(io.LimitReader(r, 256), 256)
	header, err := reader.ReadString('\n')
	if err != nil {
		return fail(err)
	}
	fields := strings.Fields(header)
	if len(fields) != 4 || fields[0] != "START" || fields[1] != "1" || len(fields[2]) > 64 {
		return fail(errors.New("invalid headless startup header"))
	}
	n, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return fail(errors.New("invalid headless startup deadline"))
	}
	deadline := time.Unix(0, n)
	if !time.Now().Before(deadline) {
		return fail(errors.New("headless startup deadline expired"))
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	b := &headlessStartup{control: r, status: w, attempt: fields[2], deadline: deadline, cancel: cancel, decision: make(chan error, 1)}
	b.ctx = context.WithValue(ctx, startupKey{}, b)
	go func() {
		line, e := reader.ReadString('\n')
		if e == nil && line == "COMMIT "+b.attempt+"\n" {
			b.committed.Store(true)
			b.decision <- nil
			return
		}
		e = errors.Join(errors.New("headless startup aborted"), e)
		cancel(e)
		b.decision <- e
	}()
	return b, nil
}
func (b *headlessStartup) check() error {
	if err := b.ctx.Err(); err != nil {
		return context.Cause(b.ctx)
	}
	if !b.committed.Load() && !time.Now().Before(b.deadline) {
		return errors.New("headless startup deadline expired")
	}
	return nil
}
func (b *headlessStartup) writeStatus(s string) error {
	m, err := redaction.Environment(os.Environ())
	if err != nil {
		return err
	}
	if err := redaction.ValidateGenerated(m, s); err != nil {
		return err
	}
	b.statusMu.Lock()
	defer b.statusMu.Unlock()
	_, err = io.WriteString(b.status, s)
	return err
}
func (b *headlessStartup) ready() error {
	if b.committed.Load() {
		return b.ctx.Err()
	}
	if err := b.check(); err != nil {
		return err
	}
	if err := b.writeStatus("PREPARED " + b.attempt + "\n"); err != nil {
		return err
	}
	select {
	case err := <-b.decision:
		return err
	case <-b.ctx.Done():
		return context.Cause(b.ctx)
	}
}
func (b *headlessStartup) finish() {
	if !b.committed.Load() {
		_ = b.writeStatus("CANCELLED " + b.attempt + "\n")
	}
	_ = b.control.Close()
	_ = b.status.Close()
}
func startupFromContext(ctx context.Context) *headlessStartup {
	b, _ := ctx.Value(startupKey{}).(*headlessStartup)
	return b
}

type collectorStartupIdentity struct {
	pid     int
	started time.Time
	exe     string
}
type headlessWorkerLaunch struct {
	pid              int
	cmd              *exec.Cmd
	control, status  *os.File
	attempt          string
	deadline         time.Time
	collector        collectorStartupIdentity
	reader           *bufio.Reader
	collectorPending bool
	abortTimeout     <-chan time.Time
	// test doubles own their cancellation and release; no synthetic PID is signalled.
	awaitFn   func() error
	abortFn   func() error
	releaseFn func() error
}

var headlessWorkerCommand = exec.Command

func spawnOwnedHeadlessWorker(exe string, args []string, dir string, deadline time.Time, inputs runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	sr, sw, err := os.Pipe()
	if err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, err
	}
	success := false
	defer func() {
		_ = r.Close()
		_ = sw.Close()
		if !success {
			_ = w.Close()
			_ = sr.Close()
		}
	}()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	attempt := hex.EncodeToString(nonce[:])
	header := fmt.Sprintf("START 1 %s %d\n", attempt, deadline.UnixNano())
	if _, err := io.WriteString(w, header); err != nil {
		return nil, err
	}

	cmd := headlessWorkerCommand(exe, args...)
	cmd.Dir = dir
	cmd.Env = inputs.Environ()
	cmd.ExtraFiles = append([]*os.File{r, sw}, cmd.ExtraFiles...)
	cmd.SysProcAttr = detachSysProcAttr()
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	success = true
	return &headlessWorkerLaunch{pid: cmd.Process.Pid, cmd: cmd, control: w, status: sr, attempt: attempt, deadline: deadline}, nil
}
func (p *headlessWorkerLaunch) awaitAndCommit(ctx context.Context) error {
	if p.awaitFn != nil {
		return p.awaitFn()
	}
	defer func() { _ = p.control.Close() }()
	if err := p.status.SetReadDeadline(p.deadline); err != nil {
		return err
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = p.status.SetReadDeadline(time.Now()); close(interrupted) })
	defer func() {
		if !stop() {
			<-interrupted
		}
	}()
	if p.reader == nil {
		p.reader = bufio.NewReaderSize(io.LimitReader(p.status, 1024), 1024)
	}
	reader := p.reader
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return errors.Join(errors.New("worker startup did not become ready"), err)
		}
		if len(line) > 1024 {
			return errors.New("oversized startup status")
		}
		if line == "COLLECTOR_STARTING "+p.attempt+"\n" {
			p.collectorPending = true
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "COLLECTOR" {
			pid, e := strconv.Atoi(fields[1])
			if e != nil || pid <= 1 {
				return errors.New("invalid collector identity")
			}
			identity, e := procidentity.Probe(pid)
			if e != nil {
				return fmt.Errorf("collector identity unavailable: %w", e)
			}
			if timefmt.Format(identity.StartedAt) != fields[2] {
				return errors.New("collector birth mismatch")
			}
			p.collector = collectorStartupIdentity{pid: pid, started: identity.StartedAt, exe: identity.Exe}
			p.collectorPending = false
			continue
		}
		if line != "PREPARED "+p.attempt+"\n" {
			return errors.New("worker startup refused")
		}
		if ctx.Err() != nil || !time.Now().Before(p.deadline) {
			return errors.New("worker startup deadline expired")
		}
		if err = writeStartupDecision(p.control, []byte("COMMIT "+p.attempt+"\n")); err != nil {
			return err
		}
		_ = p.status.Close()
		return nil // Acceptance is irrevocable; there is no later ACK timeout.
	}
}
func (p *headlessWorkerLaunch) release() error {
	if p.releaseFn != nil {
		return p.releaseFn()
	}
	return p.cmd.Process.Release()
}
func (p *headlessWorkerLaunch) abort() error {
	if p.abortFn != nil {
		return p.abortFn()
	}
	_ = p.control.Close()
	defer func() { _ = p.status.Close() }()
	cutoff := time.Now().Add(executor.TerminalDrainBudget + execproc.CLIWaitDelay)
	census := make(chan error, 1)
	go func() { census <- p.abortCensus() }()
	_ = p.status.SetReadDeadline(cutoff)
	if p.reader == nil {
		p.reader = bufio.NewReaderSize(p.status, 1024)
	}
	acknowledged := make(chan bool, 1)
	go func() {
		line, e := p.reader.ReadString('\n')
		acknowledged <- e == nil && line == "CANCELLED "+p.attempt+"\n"
	}()
	timeout := p.abortTimeout
	if timeout == nil {
		timeout = time.After(time.Until(cutoff))
	}
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	var result error
	select {
	case err := <-done:
		if p.cmd.ProcessState == nil {
			result = errors.Join(errors.New("worker join unconfirmed"), err)
		}
	case <-timeout:
		result = errors.New("startup cleanup unconfirmed after cancellation cutoff")
		// Take topology evidence while the unreaped worker still pins its PID.
		// Even a successful kill cannot turn unreadable/reparented children into
		// a clean refusal. Retain that uncertainty in the returned error.
		select {
		case evidence := <-census:
			result = errors.Join(result, evidence)
		default:
			result = errors.Join(result, errors.New("pre-kill child census unconfirmed at cancellation cutoff"))
		}
		_ = p.cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(execproc.StdioWaitDelay):
			result = errors.Join(result, errors.New("worker join unconfirmed"))
		}
	}
	if p.collectorPending {
		result = errors.Join(result, errors.New("startup collector identity handoff unconfirmed"))
	}
	select {
	case ack := <-acknowledged:
		if !ack && p.collector.pid > 1 {
			result = errors.Join(result, errors.New("startup cancellation acknowledgment unconfirmed"))
		}
	default:
		// The joined child may have queued its receipt before this reader was
		// scheduled. Keep the existing cleanup cutoff while consuming it.
		if !<-acknowledged && p.collector.pid > 1 {
			result = errors.Join(result, errors.New("startup cancellation acknowledgment unconfirmed"))
		}
	}
	if p.collector.pid > 1 {
		identity, err := procidentity.Probe(p.collector.pid)
		if errors.Is(err, procidentity.ErrProcessGone) {
			return result
		}
		if err != nil {
			return errors.Join(result, fmt.Errorf("collector absence unconfirmed: %w", err))
		}
		if identity.StartedAt.Equal(p.collector.started) && identity.Exe != p.collector.exe {
			return errors.Join(result, errors.New("collector executable changed; disappearance unconfirmed"))
		}
		if identity.StartedAt.Equal(p.collector.started) && identity.Exe == p.collector.exe {
			ctx, cancel := context.WithTimeout(context.Background(), execproc.StdioWaitDelay)
			defer cancel()
			// Bind the stop to kernel birth/version, not a check-then-kill PID.
			e := (procidentity.ExecutionProbe{}).SignalOwned(ctx, execproc.ProcessIdentity{PID: p.collector.pid, Birth: timefmt.Format(p.collector.started)})
			return errors.Join(result, e, errors.New("collector disappearance unconfirmed"))
		}
	}
	return result
}

// abortCensus records the remaining direct children before forced parent loss.
// It never discovers processes by name or grants permission to signal a PID.
func (p *headlessWorkerLaunch) abortCensus() error {
	ctx, cancel := context.WithTimeout(context.Background(), execproc.StdioWaitDelay)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		rows, err := (procidentity.ExecutionProbe{}).Census(ctx)
		if err != nil {
			result <- fmt.Errorf("pre-kill child census unconfirmed: %w", err)
			return
		}
		var retained []execproc.ProcessIdentity
		for _, row := range rows {
			if row.ParentPID == p.pid {
				retained = append(retained, row)
			}
		}
		if len(retained) != 0 {
			result <- fmt.Errorf("startup child disappearance unconfirmed: %+v", retained)
			return
		}
		result <- nil
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return errors.New("pre-kill child census unconfirmed at deadline")
	}
}
