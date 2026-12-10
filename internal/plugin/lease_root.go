package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
)

type leaseRootEntry struct {
	root        string
	directory   *os.File
	identity    os.FileInfo
	authority   coreplugin.LeaseRootAuthority
	correlation coreplugin.LeaseRootCorrelation
	done        chan struct{}
}

// LeaseRootRegistry is process-local provenance, not plugin/domain storage.
// There is intentionally no wire operation that can register a directory.
type LeaseRootRegistry struct {
	mu          sync.Mutex
	listener    net.Listener
	dir         string
	control     *os.File // lifetime lock; the kernel releases it even on SIGKILL
	incarnation string
	entries     map[string]*leaseRootEntry
	secrets     map[string]string
	done        chan struct{}
	closed      bool
	connections map[net.Conn]bool
	wg          sync.WaitGroup
}

var leaseRootRandom = coreplugin.LeaseRootRandom

func NewLeaseRootRegistry() (*LeaseRootRegistry, error) {
	// Do not use the engine's TMPDIR: control paths must remain outside roots
	// the engine can populate, and Unix socket addresses have a small size cap.
	control, err := newLeaseRootControlDirectory("/tmp")
	if err != nil {
		return nil, err
	}
	dir := control.Name()
	cleanup := func() { _ = os.RemoveAll(dir); _ = control.Close() }
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		cleanup()
		return nil, err
	}
	id, err := leaseRootRandom()
	if err != nil {
		cleanup()
		return nil, err
	}
	listener, err := net.Listen("unix", filepath.Join(canonical, "verify.sock"))
	if err != nil {
		cleanup()
		return nil, err
	}
	if err := os.Chmod(listener.Addr().String(), 0600); err != nil {
		_ = listener.Close()
		cleanup()
		return nil, err
	}
	r := &LeaseRootRegistry{listener: listener, dir: canonical, control: control, incarnation: id, entries: make(map[string]*leaseRootEntry), secrets: make(map[string]string), done: make(chan struct{}), connections: make(map[net.Conn]bool)}
	r.wg.Add(1)
	go r.accept()
	return r, nil
}

func (r *LeaseRootRegistry) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	close(r.done)
	_ = r.listener.Close()
	for conn := range r.connections {
		_ = conn.Close()
	}
	for ref, e := range r.entries {
		delete(r.entries, ref)
		close(e.done)
		_ = e.directory.Close()
	}
	r.mu.Unlock()
	r.wg.Wait()
	_ = os.RemoveAll(r.dir)
	_ = r.control.Close()
}

func (r *LeaseRootRegistry) Bootstrap(audience string) (coreplugin.LeaseRootBootstrap, error) {
	r.mu.Lock()
	if r.closed || audience == "" {
		r.mu.Unlock()
		return coreplugin.LeaseRootBootstrap{}, coreplugin.ErrLeaseRootRevoked
	}
	secret := r.secrets[audience]
	r.mu.Unlock()
	if secret == "" {
		var err error
		secret, err = leaseRootRandom()
		if err != nil {
			return coreplugin.LeaseRootBootstrap{}, err
		}
		if err := redaction.Issued.Admit(secret); err != nil {
			return coreplugin.LeaseRootBootstrap{}, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return coreplugin.LeaseRootBootstrap{}, coreplugin.ErrLeaseRootRevoked
	}
	if existing := r.secrets[audience]; existing != "" {
		secret = existing
	} else {
		r.secrets[audience] = secret
	}
	return coreplugin.LeaseRootBootstrap{Address: r.listener.Addr().String(), Incarnation: r.incarnation, Audience: audience, Secret: secret}, nil
}

func (r *LeaseRootRegistry) RegisterLeaseRoot(ctx context.Context, root string, authority coreplugin.LeaseRootAuthority, correlation coreplugin.LeaseRootCorrelation) (coreplugin.LeaseRootContext, func(), error) {
	var zero coreplugin.LeaseRootContext
	if authority == nil || ctx.Err() != nil || !filepath.IsAbs(root) || correlation.RunID == "" || correlation.ExecutionID == "" || correlation.TaskID == "" {
		return zero, nil, errors.New("lease_root_registration_invalid")
	}
	if _, _, err := authority.LeaseRootValidity(); err != nil {
		return zero, nil, err
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return zero, nil, err
	}
	directory, err := os.Open(canonical)
	if err != nil {
		return zero, nil, err
	}
	identity, err := directory.Stat()
	if err != nil || !identity.IsDir() {
		_ = directory.Close()
		return zero, nil, errors.New("lease_root_registration_invalid")
	}
	ref, err := leaseRootRandom()
	if err != nil {
		_ = directory.Close()
		return zero, nil, err
	}
	if err := redaction.Issued.Admit(ref); err != nil {
		_ = directory.Close()
		return zero, nil, err
	}
	entry := &leaseRootEntry{canonical, directory, identity, authority, correlation, make(chan struct{})}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = directory.Close()
		return zero, nil, coreplugin.ErrLeaseRootRevoked
	}
	r.entries[ref] = entry
	r.mu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			r.mu.Lock()
			if r.entries[ref] == entry {
				delete(r.entries, ref)
				close(entry.done)
				_ = directory.Close()
			}
			r.mu.Unlock()
		})
	}
	return coreplugin.LeaseRootContext{Version: 1, Reference: ref, HostIncarnation: r.incarnation, LeaseRootCorrelation: correlation}, release, nil
}

func (r *LeaseRootRegistry) accept() {
	defer r.wg.Done()
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		if r.closed || len(r.connections) >= 64 {
			r.mu.Unlock()
			_ = conn.Close()
			continue
		}
		r.connections[conn] = true
		r.wg.Add(1)
		r.mu.Unlock()
		go func() {
			defer r.wg.Done()
			defer func() { r.mu.Lock(); delete(r.connections, conn); r.mu.Unlock(); _ = conn.Close() }()
			r.serve(conn)
		}()
	}
}

// leaseRootReasonWriteWindow bounds the write of a frame that ends a permit.
const leaseRootReasonWriteWindow = time.Second

func (r *LeaseRootRegistry) serve(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	raw, err := transport.NewReader(conn, transport.WithBuffer(coreplugin.LeaseRootFrameLimit)).ReadFrame()
	if err != nil {
		return
	}
	var req transport.Request
	if jsonstrict.Decode(raw, &req) != nil || req.Type != transport.TypeRequest || req.Component != "workspace_root" || req.Method != "verify" {
		return
	}
	// Inspect untrusted audience solely to select a verification key, never to
	// grant authority. The authenticated decode below is the admission boundary.
	var unsigned struct {
		Payload json.RawMessage `json:"payload"`
		MAC     string          `json:"mac"`
	}
	var query coreplugin.LeaseRootQuery
	if jsonstrict.Decode(req.Params, &unsigned) != nil || json.Unmarshal(unsigned.Payload, &query) != nil {
		return
	}
	r.mu.Lock()
	secret := r.secrets[query.Context.Audience]
	r.mu.Unlock()
	if coreplugin.DecodeLeaseRootMessage(req.Params, secret, "request", &query) != nil || query.Context.Validate() != nil || query.Nonce != req.RequestID {
		return
	}
	start := time.Now()
	r.mu.Lock()
	entry := r.entries[query.Context.Reference]
	r.mu.Unlock()
	writer := transport.NewWriter(conn)
	for seq := uint64(1); ; seq++ {
		// Anchor BEFORE taking the authority snapshot. Filesystem checks or
		// scheduling after that snapshot must never extend the lease horizon.
		elapsed := time.Since(start)
		remaining, revoked, reason := r.validate(entry, query)
		frame := coreplugin.LeaseRootPermitFrame{Query: query, Sequence: seq, Elapsed: int64(elapsed), Remaining: int64(remaining), Reason: reason}
		encoded, err := coreplugin.EncodeLeaseRootMessage(secret, "response", frame)
		if err != nil {
			return
		}
		window := min(time.Second, max(remaining, time.Millisecond))
		if reason != "" {
			// The permit ends either way; the reason is the client's only
			// diagnostic, so it is not held to the lease's spent remaining time.
			window = leaseRootReasonWriteWindow
		}
		_ = conn.SetWriteDeadline(time.Now().Add(window))
		if writer.WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: encoded}) != nil || reason != "" {
			return
		}
		timer := time.NewTimer(min(100*time.Millisecond, max(remaining/4, time.Millisecond)))
		select {
		case <-timer.C:
		case <-revoked:
			timer.Stop()
		case <-r.done:
			timer.Stop()
			return
		case <-entry.done:
			timer.Stop()
			return
		}
	}
}

func (r *LeaseRootRegistry) validate(entry *leaseRootEntry, q coreplugin.LeaseRootQuery) (time.Duration, <-chan struct{}, string) {
	if entry == nil || q.Context.HostIncarnation != r.incarnation || q.Context.LeaseRootCorrelation != entry.correlation {
		return 0, nil, "lease_root_unattested"
	}
	select {
	case <-entry.done:
		return 0, nil, "lease_root_revoked"
	default:
	}
	remaining, done, err := entry.authority.LeaseRootValidity()
	if err != nil || remaining <= 0 {
		if errors.Is(err, coreplugin.ErrLeaseRootExpired) {
			return 0, nil, "lease_root_expired"
		}
		return 0, nil, "lease_root_revoked"
	}
	canonical, err := filepath.EvalSymlinks(q.Root)
	if err != nil || canonical != entry.root || q.Root != canonical {
		return 0, nil, "lease_root_mismatch"
	}
	identity, err := os.Lstat(canonical)
	if err != nil || !identity.IsDir() || !os.SameFile(identity, entry.identity) {
		return 0, nil, "lease_root_mismatch"
	}
	return remaining, done, ""
}
