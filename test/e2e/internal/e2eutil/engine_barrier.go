//go:build unix

package e2eutil

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// EngineObservation is an actual fake-engine process boundary, not a runner
// event. Continue acknowledges this boundary and releases that process only.
type EngineObservation struct {
	Phase, State, CWD, Branch, Base, Head, Prompt string
	PID                                           int
	Argv                                          []string
	continueOnce                                  sync.Once
	continueFn                                    func() error
	continueErr                                   error
}

func (o *EngineObservation) Continue() error {
	o.continueOnce.Do(func() { o.continueErr = o.continueFn() })
	return o.continueErr
}

// EngineBarrier owns one socket and the complete per-process observation log.
// Closing it joins receivers before closing their channel, including failures.
type EngineBarrier struct {
	Address string
	Events  <-chan *EngineObservation
	Errors  <-chan error
	mu      sync.Mutex
	seen    []*EngineObservation
	conns   map[net.Conn]bool
	closed  bool
	wg      sync.WaitGroup
}

func NewEngineBarrier(t *testing.T, logPath string) *EngineBarrier {
	t.Helper()
	// Keep Unix socket paths below the platform limit even with long subtest names.
	dir, err := os.MkdirTemp("", "weft-ud-")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "engine"))
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		_ = listener.Close()
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	events, faults := make(chan *EngineObservation, 64), make(chan error, 64)
	b := &EngineBarrier{Address: listener.Addr().String(), Events: events, Errors: faults, conns: make(map[net.Conn]bool)}
	report := func(err error) {
		b.mu.Lock()
		closed := b.closed
		b.mu.Unlock()
		if !closed {
			select {
			case faults <- err:
			default:
			}
		}
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			b.mu.Lock()
			if b.closed {
				b.mu.Unlock()
				_ = conn.Close()
				return
			}
			b.conns[conn] = true
			b.wg.Add(1)
			b.mu.Unlock()
			go func() {
				defer b.wg.Done()
				defer func() { b.mu.Lock(); delete(b.conns, conn); b.mu.Unlock(); _ = conn.Close() }()
				decoder := json.NewDecoder(conn)
				for {
					o := &EngineObservation{}
					if err := decoder.Decode(o); err != nil {
						// EOF is expected after success, interruption or an owned kill.
						return
					}
					o.continueFn = func() error { _, err := fmt.Fprintln(conn, "continue"); return err }
					b.mu.Lock()
					b.seen = append(b.seen, o)
					writeErr := json.NewEncoder(log).Encode(o)
					b.mu.Unlock()
					if writeErr != nil {
						report(writeErr)
						return
					}
					select {
					case events <- o:
					default:
						report(fmt.Errorf("engine observation buffer exhausted"))
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() {
		b.mu.Lock()
		b.closed = true
		for conn := range b.conns {
			_ = conn.Close()
		}
		b.mu.Unlock()
		_ = listener.Close()
		b.wg.Wait()
		close(events)
		close(faults)
		_ = log.Close()
		_ = os.RemoveAll(dir)
	})
	return b
}

func (b *EngineBarrier) Snapshot() []*EngineObservation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*EngineObservation(nil), b.seen...)
}
