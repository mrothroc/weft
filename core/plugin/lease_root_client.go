package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"path/filepath"
	"sync"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

type LeaseRootBootstrap struct {
	Address     string
	Incarnation string
	Audience    string
	Secret      string
}

func LeaseRootBootstrapFromEnvironment(getenv func(string) string) LeaseRootBootstrap {
	return LeaseRootBootstrap{getenv(LeaseRootEnvKeys[0]), getenv(LeaseRootEnvKeys[1]), getenv(LeaseRootEnvKeys[2]), getenv(LeaseRootEnvKeys[3])}
}

func (b LeaseRootBootstrap) Environment() map[string]string {
	return map[string]string{LeaseRootEnvKeys[0]: b.Address, LeaseRootEnvKeys[1]: b.Incarnation, LeaseRootEnvKeys[2]: b.Audience, LeaseRootEnvKeys[3]: b.Secret}
}

// LeaseRootPermit is live only while the owning host answers and its ordinary
// acquisition authority remains finite. Never serialize or cache this permit.
type LeaseRootPermit struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	conn      net.Conn
	done      chan struct{}
	once      sync.Once
	bootstrap LeaseRootBootstrap
	value     LeaseRootContext
	root      string
}

func (p *LeaseRootPermit) Root() string { return p.root }

func (p *LeaseRootPermit) Context() context.Context { return p.ctx }
func (p *LeaseRootPermit) Close() {
	p.once.Do(func() { p.cancel(context.Canceled); _ = p.conn.Close() })
	<-p.done
}

// Recheck requires a new authenticated response, including after generator exit.
func (p *LeaseRootPermit) Recheck(ctx context.Context) error {
	if err := context.Cause(p.ctx); err != nil {
		return err
	}
	fresh, err := p.bootstrap.Verify(ctx, p.value, p.root)
	if err != nil {
		return err
	}
	fresh.Close()
	return nil
}

func (b LeaseRootBootstrap) Verify(ctx context.Context, value LeaseRootContext, root string) (*LeaseRootPermit, error) {
	if err := value.Validate(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(b.Address) || !leaseRootRandomValid(b.Secret) || value.HostIncarnation != b.Incarnation || value.Audience != b.Audience {
		return nil, errors.New("lease_root_verifier_unavailable")
	}
	if !filepath.IsAbs(root) {
		return nil, errors.New("lease_root_mismatch")
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, errors.New("lease_root_mismatch")
	}
	nonce, err := LeaseRootRandom()
	if err != nil {
		return nil, err
	}
	query := LeaseRootQuery{value, canonical, nonce}
	params, err := EncodeLeaseRootMessage(b.Secret, "request", query)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	dialCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "unix", b.Address)
	if err != nil {
		return nil, errors.New("lease_root_verifier_unavailable")
	}
	deadline := start.Add(time.Second)
	if bound, ok := ctx.Deadline(); ok && bound.Before(deadline) {
		deadline = bound
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	reader := transport.NewReader(conn, transport.WithBuffer(LeaseRootFrameLimit))
	if err := transport.NewWriter(conn).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "workspace_root", Method: "verify", RequestID: nonce, Params: params}); err != nil {
		stop()
		_ = conn.Close()
		return nil, errors.New("lease_root_verifier_unavailable")
	}
	read := func(sequence uint64) error {
		raw, err := reader.ReadFrame()
		if err != nil {
			return errors.New("lease_root_verifier_unavailable")
		}
		var response transport.Response
		if err := jsonstrict.Decode(raw, &response); err != nil || response.Type != transport.TypeResponse || response.RequestID != nonce || response.Error != nil {
			return errors.New("lease_root_message_invalid")
		}
		var frame LeaseRootPermitFrame
		if err := DecodeLeaseRootMessage(response.Result, b.Secret, "response", &frame); err != nil {
			return err
		}
		if frame.Query != query || frame.Sequence != sequence {
			return errors.New("lease_root_replay_refused")
		}
		if frame.Reason != "" {
			return leaseRootReasonError(frame.Reason)
		}
		if frame.Remaining <= 0 || frame.Elapsed < 0 || frame.Elapsed > math.MaxInt64-frame.Remaining {
			return ErrLeaseRootExpired
		}
		// The host's elapsed clock starts after receiving our request; anchoring
		// it at our earlier send time conservatively accounts for transit time.
		until := start.Add(time.Duration(frame.Elapsed + frame.Remaining))
		if !time.Now().Before(until) {
			return ErrLeaseRootExpired
		}
		return conn.SetDeadline(until)
	}
	if err := read(1); err != nil {
		stop()
		_ = conn.Close()
		return nil, err
	}
	permitCtx, permitCancel := context.WithCancelCause(ctx)
	p := &LeaseRootPermit{ctx: permitCtx, cancel: permitCancel, conn: conn, done: make(chan struct{}), bootstrap: b, value: value, root: canonical}
	go func() {
		defer close(p.done)
		defer stop()
		defer func() { _ = conn.Close() }()
		for seq := uint64(2); ; seq++ {
			if err := read(seq); err != nil {
				permitCancel(err)
				return
			}
		}
	}()
	return p, nil
}

// DecodeLeaseRootContext refuses null, aliases, duplicate keys and partial data.
func DecodeLeaseRootContext(raw json.RawMessage) (*LeaseRootContext, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value LeaseRootContext
	if err := jsonstrict.Decode(raw, &value, jsonstrict.WithMaxBytes(LeaseRootFrameLimit)); err != nil {
		return nil, errors.New("lease_root_context_invalid")
	}
	if err := value.Validate(); err != nil {
		return nil, err
	}
	return &value, nil
}

type verifiedLeaseRootContextKey struct{}

func WithLeaseRootContext(ctx context.Context, value *LeaseRootContext) context.Context {
	return context.WithValue(ctx, verifiedLeaseRootContextKey{}, value)
}
func IncomingLeaseRootContext(ctx context.Context) *LeaseRootContext {
	value, _ := ctx.Value(verifiedLeaseRootContextKey{}).(*LeaseRootContext)
	return value
}

// leaseRootReasonError returns the package sentinel for a known reason, so
// callers can match it with errors.Is.
func leaseRootReasonError(reason string) error {
	for _, known := range []error{ErrLeaseRootExpired, ErrLeaseRootRevoked} {
		if reason == known.Error() {
			return known
		}
	}
	return errors.New(reason)
}
