package cliartifact

import (
	"context"
	"errors"
	"sync"
	"time"
)

// driverProofContent binds a published ready proof to the exact bytes it was
// verified against. It is the Linux reuse check: the metadata stamp cannot
// distinguish a same-size in-place rewrite, so the three proof files are
// re-read and compared.
type driverProofContent struct {
	executablePath string
	recipePath     string
	sidecarPath    string
	executableSHA  string
	recipeSHA      string
	sidecarSHA     string
}

func (p *driverProofContent) matches() bool {
	executable, err := fileDigest(p.executablePath)
	if err != nil || executable != p.executableSHA {
		return false
	}
	receipt, err := fileDigest(p.recipePath)
	if err != nil || receipt != p.recipeSHA {
		return false
	}
	sidecar, err := fileDigest(p.sidecarPath)
	if err != nil || sidecar != p.sidecarSHA {
		return false
	}
	return true
}

type driverProofEntry struct {
	path    string
	fresh   func(string) bool
	content *driverProofContent
	// driver marks an entry published by the CLI-driver path, which must carry
	// content. The generic acquire() used by cache tests is not a driver entry.
	driver bool
}

func (e driverProofEntry) contentFresh() bool {
	if !requireVerifiedContent() {
		return true
	}
	if e.content == nil {
		return !e.driver
	}
	return e.content.matches()
}

type driverProofFlight struct {
	done chan struct{}
	err  error
}

// The registry owns completed proof publication, not compilation or resolution.
type driverProofCache struct {
	mu      sync.Mutex
	ready   map[string]driverProofEntry
	flights map[string]*driverProofFlight
}

func (c *driverProofCache) acquire(ctx context.Context, key string, fresh func(string) bool, prove func() (string, error)) (path string, err error) {
	return c.acquireWithContent(ctx, key, fresh, prove, nil, false)
}

// acquireWithContent performs the Linux content check before reusing a ready
// entry. content returns the expected digests computed during publication; a
// driver=true entry must prove content and never reuse a nil-content one.
func (c *driverProofCache) acquireWithContent(ctx context.Context, key string, fresh func(string) bool, prove func() (string, error), content func(string) *driverProofContent, driver bool) (path string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c.mu.Lock()
	if c.ready == nil {
		c.ready = map[string]driverProofEntry{}
		c.flights = map[string]*driverProofFlight{}
	}
	if entry, ok := c.ready[key]; ok && entry.fresh(entry.path) {
		// The identity stamps bracket the content reads so a change during the
		// check still fails. Non-Linux keeps the single metadata check.
		if !requireVerifiedContent() || (entry.contentFresh() && entry.fresh(entry.path)) {
			c.mu.Unlock()
			return entry.path, nil
		}
	}
	delete(c.ready, key)
	if flight := c.flights[key]; flight != nil {
		c.mu.Unlock()
		proofMetrics.keyWaits.Add(1)
		start := time.Now()
		defer func() { proofMetrics.keyWaitNanos.Add(time.Since(start).Nanoseconds()) }()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-flight.done:
			if flight.err != nil {
				if ctx.Err() == nil && (errors.Is(flight.err, context.Canceled) || errors.Is(flight.err, context.DeadlineExceeded)) {
					return c.acquireWithContent(ctx, key, fresh, prove, content, driver)
				}
				return "", flight.err
			}
			// Recheck completed evidence after waiting; it may have been
			// replaced while another caller owned the proof.
			return c.acquireWithContent(ctx, key, fresh, prove, content, driver)
		}
	}
	flight := &driverProofFlight{done: make(chan struct{})}
	c.flights[key] = flight
	c.mu.Unlock()
	completed := false
	defer func() {
		// Unwinding a panic must release waiters without publishing a proof.
		// Do not recover: the original panic continues to the caller.
		if !completed {
			err = errors.New("driver proof panicked")
		}
		c.mu.Lock()
		if err == nil {
			entry := driverProofEntry{path: path, fresh: fresh, driver: driver}
			if content != nil {
				entry.content = content(path)
			}
			c.ready[key] = entry
		} else {
			path = ""
		}
		flight.err = err
		delete(c.flights, key)
		close(flight.done)
		c.mu.Unlock()
	}()
	path, err = prove()
	completed = true
	if err == nil {
		err = ctx.Err()
	}
	return path, err
}

func (c *driverProofCache) discard(key string) {
	c.mu.Lock()
	delete(c.ready, key)
	c.mu.Unlock()
}
