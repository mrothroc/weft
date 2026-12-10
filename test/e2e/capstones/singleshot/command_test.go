//go:build darwin || linux

package singleshot

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

const cliIdleLimit = 50 * time.Second

var errCLIStalled = errors.New("CLI made no progress for " + cliIdleLimit.String())

type singleShotCommand struct {
	*exec.Cmd
	ctx    context.Context
	stdout cliProgress
	stderr bytes.Buffer
}

func (f *singleShotFixture) command(parent context.Context, args ...string) (*singleShotCommand, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	c := &singleShotCommand{
		Cmd:    exec.CommandContext(ctx, f.binary, args...),
		ctx:    ctx,
		stdout: cliProgress{lastProgress: time.Now()},
	}
	c.Dir, c.Env = f.root, f.env
	c.WaitDelay = time.Second
	c.Stdout, c.Stderr = &c.stdout, &c.stderr
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		c.stdout.watch(ctx, cancel)
	}()
	return c, func() {
		cancel(nil)
		<-stopped
	}
}

func (c *singleShotCommand) result(t assertionContext, err error) (string, string, int) {
	t.Helper()
	out, stderr := c.stdout.buffer.String(), c.stderr.String()
	if errors.Is(context.Cause(c.ctx), errCLIStalled) {
		t.Fatalf("CLI %v: %v\nstdout:\n%s\nstderr:\n%s", c.Args[1:], errCLIStalled, out, stderr)
	}
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("CLI %v: %v", c.Args[1:], err)
		}
		code = exit.ExitCode()
	}
	return out, stderr, code
}

// cliProgress captures stdout and tracks new gate evaluations. Commands with no
// gate events retain the same hang bound. Engine output, findings and replayed
// evaluations cannot extend it.
type cliProgress struct {
	buffer       bytes.Buffer
	scanned      int
	lastSequence uint64

	mu           sync.Mutex
	lastProgress time.Time
}

func (p *cliProgress) Write(data []byte) (int, error) {
	n, err := p.buffer.Write(data)
	for {
		raw, _, complete := bytes.Cut(p.buffer.Bytes()[p.scanned:], []byte{'\n'})
		if !complete {
			return n, err
		}
		p.scanned += len(raw) + 1
		if !bytes.HasPrefix(raw, []byte("run=")) {
			continue
		}
		line := parseWire(string(raw))[0]
		sequence, _ := strconv.ParseUint(line.get("seq"), 10, 64)
		if line.get("gate") != "" && line.get("evaluation_attempt") != "" && sequence > p.lastSequence {
			p.lastSequence = sequence
			p.mu.Lock()
			p.lastProgress = time.Now()
			p.mu.Unlock()
		}
	}
}

func (p *cliProgress) watch(ctx context.Context, cancel context.CancelCauseFunc) {
	timer := time.NewTimer(cliIdleLimit)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			p.mu.Lock()
			remaining := cliIdleLimit - time.Since(p.lastProgress)
			if remaining <= 0 {
				cancel(errCLIStalled)
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
			timer.Reset(remaining)
		}
	}
}
