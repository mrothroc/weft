package cli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/logsink"
)

var captureCollectorCommand = func(exe, path string) *exec.Cmd {
	return exec.Command(exe, "worker", "start", "--"+flagHeadlessLogCollector, "--"+flagHeadlessLogPath, path)
}
var captureDup = dupTo
var captureClientFactory = logsink.NewCaptureClient

// structuredCaptureWriter redacts one complete TextHandler record before it can mix with raw writers.
type structuredCaptureWriter struct {
	mu       sync.Mutex
	redactor *logsink.Redactor
	writer   io.Writer
	disabled atomic.Bool
}

func (w *structuredCaptureWriter) Write(p []byte) (int, error) {
	if w.disabled.Load() {
		return len(p), nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.disabled.Load() {
		return len(p), nil
	}
	data := []byte(w.redactor.Redact(string(p)))
	for len(data) > 0 {
		n, err := w.writer.Write(data)
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, io.ErrShortWrite
		}
		data = data[n:]
	}
	return len(p), nil
}

type captureFuse interface{ Stop() bool }

var armCaptureFuse = func(fn func()) captureFuse {
	return time.AfterFunc(executor.TerminalDrainBudget+execproc.CLIWaitDelay, fn)
}

type workerLogCapture struct {
	cmd         *exec.Cmd
	client      *logsink.CaptureClient
	shutdown    *os.File
	structured  *os.File
	managed     *os.File
	uninstall   func()
	unbarrier   func()
	lifetime    *os.File
	done        chan struct{}
	waitErr     error // read only after done
	closing     atomic.Bool
	writer      *structuredCaptureWriter
	signals     chan os.Signal
	stopSignals chan struct{}
	once        sync.Once
	closeErr    error
}

func startCapture(path string) (*workerLogCapture, error) {
	ctx, cancel := context.WithTimeout(context.Background(), workerStartReadyTimeout)
	defer cancel()
	return startCaptureContext(ctx, path)
}

// startCaptureContext is the real transport startup. Supervision is attached by the worker,
// separately, so endpoint-ownership tests can exercise this exact cleanup without a shutdown race.
func startCaptureContext(ctx context.Context, path string) (result *workerLogCapture, err error) {
	if _, err = redaction.Environment(os.Environ()); err != nil {
		return nil, err
	}
	savedOut, err := duplicateCaptureFile(os.Stdout)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savedOut.Close() }()
	savedErr, err := duplicateCaptureFile(os.Stderr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savedErr.Close() }()
	type pipe struct{ r, w *os.File }
	pipes := map[int]pipe{}
	for fd := 3; fd <= 11; fd++ {
		r, w, e := os.Pipe()
		if e != nil {
			for _, p := range pipes {
				_ = p.r.Close()
				_ = p.w.Close()
			}
			return nil, e
		}
		pipes[fd] = pipe{r, w}
	}
	// All endpoints are private CLOEXEC handles until explicitly mapped by dup2.
	defer func() {
		for fd, p := range pipes {
			if err != nil {
				_ = p.r.Close()
				_ = p.w.Close()
				continue
			}
			if fd != 4 && fd != 7 && fd != 8 && fd != 10 && fd != 11 {
				_ = p.w.Close()
			}
			if fd != 10 {
				_ = p.r.Close()
			}
		}
	}()
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := captureCollectorCommand(exe, path)
	cmd.Env = collectorEnvironment()
	var extra []*os.File
	for fd := 3; fd <= 11; fd++ {
		p := pipes[fd]
		if fd == 5 || fd == 10 {
			extra = append(extra, p.w)
		} else {
			extra = append(extra, p.r)
		}
	}
	cmd.ExtraFiles = append(extra, cmd.ExtraFiles...)
	cmd.SysProcAttr = detachSysProcAttr()
	if err = cmd.Start(); err != nil {
		for _, p := range pipes {
			_ = p.r.Close()
			_ = p.w.Close()
		}
		return nil, err
	}
	for fd, p := range pipes {
		if fd == 5 || fd == 10 {
			_ = p.w.Close()
		} else {
			_ = p.r.Close()
		}
	}
	c := &workerLogCapture{cmd: cmd, lifetime: pipes[4].w, shutdown: pipes[11].w, structured: pipes[7].w, done: make(chan struct{}), stopSignals: make(chan struct{}), signals: make(chan os.Signal, 1)}
	go func() { c.waitErr = cmd.Wait(); close(c.done) }()
	redirected := false
	defer func() {
		if err != nil {
			if redirected {
				_ = redirectFile(savedOut, 1)
				_ = redirectFile(savedErr, 2)
			}
			_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
			if c.writer != nil {
				signal.Stop(c.signals)
				close(c.stopSignals)
			}
			if c.unbarrier != nil {
				c.unbarrier()
			}
			if c.uninstall != nil {
				c.uninstall()
			}
			for _, p := range pipes {
				_ = p.r.Close()
				_ = p.w.Close()
			}
			_ = c.terminate()
		}
	}()
	ready := pipes[5].r
	if deadline, ok := ctx.Deadline(); ok {
		_ = ready.SetReadDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = ready.Close() })
	defer stop()
	frame, readErr := bufio.NewReader(io.LimitReader(ready, 128)).ReadString('\n')
	if readErr != nil || frame != "READY 2\n" {
		return nil, errors.Join(errors.New("collector readiness refused"), readErr, ctx.Err())
	}
	_ = ready.Close()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	c.managed = pipes[8].w
	c.client = captureClientFactory(pipes[8].w, pipes[10].r)
	stopRegistration := context.AfterFunc(ctx, func() { _ = c.client.Disconnect() })
	defer stopRegistration()
	// Registration is acknowledged before any raw fd exposure or lease execution.
	if c.unbarrier, err = redaction.InstallCaptureAdmissionBarrier(c.client.Register); err != nil {
		return nil, err
	}
	c.uninstall = logsink.InstallCapture(c.client)
	c.writer = &structuredCaptureWriter{redactor: logsink.DefaultRedactor(os.Environ()), writer: c.structured}
	signal.Notify(c.signals, syscall.SIGPIPE)
	go func() {
		for {
			select {
			case <-c.signals:
			case <-c.stopSignals:
				return
			}
		}
	}()
	redirected = true
	if err = redirectFile(pipes[3].w, 1); err != nil {
		return nil, err
	}
	if err = redirectFile(pipes[6].w, 2); err != nil {
		return nil, err
	}
	if err = debug.SetCrashOutput(pipes[9].w, debug.CrashOptions{}); err != nil {
		return nil, err
	}
	_ = pipes[9].w.Close()
	handler, handlerErr := newStructuredCaptureHandler(c.writer, os.Environ())
	if handlerErr != nil {
		return nil, handlerErr
	}
	slog.SetDefault(slog.New(handler))
	return c, nil
}
func redirectFile(f *os.File, target int) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var callErr error
	err = conn.Control(func(fd uintptr) { callErr = captureDup(int(fd), target) }) // #nosec G115 -- SyscallConn supplies a small OS descriptor.
	return errors.Join(err, callErr)
}
func nullCaptureOutput() error {
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return errors.Join(redirectFile(f, 1), redirectFile(f, 2))
}
func (c *workerLogCapture) terminate() error {
	select {
	case <-c.done:
		return c.waitErr
	default:
	}
	_ = c.cmd.Process.Kill()
	select {
	case <-c.done:
		return c.waitErr
	case <-time.After(execproc.StdioWaitDelay):
		return errors.New("collector process drain unconfirmed")
	}
}
func (c *workerLogCapture) Close() error {
	c.once.Do(func() {
		c.closing.Store(true)
		if c.writer != nil {
			c.writer.disabled.Store(true)
		}
		// Dedicated shutdown cannot wait for a frozen managed writer or lifetime EOF.
		if c.shutdown != nil {
			_, e := c.shutdown.Write([]byte{'S'})
			c.closeErr = errors.Join(c.closeErr, e, c.shutdown.Close())
		}
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		_ = syscall.Close(1)
		_ = syscall.Close(2)
		if c.structured != nil {
			_ = c.structured.Close()
		}
		if c.client != nil {
			_ = c.client.StopWrites()
		}
		joined := make(chan struct{})
		go func() {
			if c.client != nil {
				c.client.Join()
			}
			close(joined)
		}()
		deadline := time.NewTimer(collectorOrdinaryBudget + collectorReleaseGrace)
		defer deadline.Stop()
		select {
		case <-joined:
		case <-deadline.C:
			if c.client != nil {
				_ = c.client.Disconnect()
			}
			c.closeErr = errors.Join(c.closeErr, errors.New("capture writers drain unconfirmed"))
			deadline.Reset(time.Nanosecond)
		}
		select {
		case <-c.done:
			c.closeErr = errors.Join(c.closeErr, c.waitErr)
		case <-deadline.C:
			c.closeErr = errors.Join(c.closeErr, errors.New("collector finalization unconfirmed"), c.terminate())
		}
		if c.client != nil {
			_ = c.client.Disconnect()
		}
		if c.unbarrier != nil {
			c.unbarrier()
		}
		if c.uninstall != nil {
			c.uninstall()
		}
		_ = c.lifetime.Close()
		signal.Stop(c.signals)
		close(c.stopSignals)
	})
	return c.closeErr
}

// superviseCapture cancels the existing worker loop only after disconnecting failed logging.
// Prepared terminal delivery and engine group teardown remain owned by core's normal shutdown.
func (c *workerLogCapture) superviseCapture(cancel context.CancelCauseFunc) func() error {
	stop, done := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var failure error
	var fuse captureFuse
	lost := func() {
		if c.closing.Load() {
			return
		}
		mu.Lock()
		failure = errors.Join(failure, errors.New("headless log collector exited"), c.waitErr)
		if fuse == nil {
			fuse = armCaptureFuse(func() { exitCLIProcess(1, true) })
		}
		if c.writer != nil {
			c.writer.disabled.Store(true)
		}
		if c.client != nil {
			_ = c.client.Disconnect()
		}
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		if c.structured != nil {
			_ = c.structured.Close()
		}
		failure = errors.Join(failure, nullCaptureOutput())
		cause := failure
		mu.Unlock()
		cancel(cause)
	}
	go func() {
		defer close(done)
		control := c.client.Failed()
		for {
			select {
			case <-stop:
				return
			case <-c.done:
				lost()
				return
			case <-control:
				control = nil
				if c.closing.Load() {
					return
				}
				if !c.client.ManagedFailure() {
					// EOF is not a managed-failure ACK. Join actual collector death before
					// claiming output disconnection/cancellation, preserving 8709 ordering.
					select {
					case <-stop:
						return
					case <-c.done:
						lost()
						return
					}
				}
				mu.Lock()
				failure = errors.New("managed log capture failed")
				if fuse == nil {
					fuse = armCaptureFuse(func() { exitCLIProcess(1, true) })
				}
				cause := failure
				mu.Unlock()
				cancel(cause) // valid fatal pipes remain attached until producer shutdown
			}
		}
	}()
	return func() error {
		close(stop)
		<-done
		mu.Lock()
		defer mu.Unlock()
		if fuse != nil {
			fuse.Stop()
		}
		return failure
	}
}
