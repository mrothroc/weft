package fleetssh

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	pluginproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

const frameWait = time.Minute

type sessionFrames struct {
	in      io.Reader
	out     io.Writer
	reader  *transport.Reader
	writer  *transport.Writer
	close   sync.Once
	writeMu sync.Mutex
}

func newFrames(in io.Reader, out io.Writer) *sessionFrames {
	return &sessionFrames{
		in: in, out: out,
		reader: transport.NewReader(in, transport.WithRequiredTerminator()),
		writer: transport.NewWriter(out),
	}
}

func (s *sessionFrames) abort() {
	s.close.Do(func() {
		for _, stream := range []any{s.in, s.out} {
			if closer, ok := stream.(io.Closer); ok {
				_ = closer.Close()
			}
		}
	})
}

// An expired frame wait is terminal. The owner must abandon the stream, since
// a partial read or write leaves its framing state unsafe for another call.
// Network connections and pipes should supply Close to release blocked I/O.
func frameOperation[T any](ctx context.Context, stream *sessionFrames, fn func() (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, frameWait)
	defer cancel()
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	type completion struct {
		value T
		err   error
	}
	done := make(chan completion, 1)
	go func() {
		value, err := fn()
		done <- completion{value, err}
	}()
	select {
	case result := <-done:
		if ctx.Err() == nil {
			return result.value, result.err
		}
	case <-ctx.Done():
	}
	stream.abort()
	return zero, ctx.Err()
}

func (s *sessionFrames) read(ctx context.Context) ([]byte, error) {
	raw, err := frameOperation(ctx, s, s.reader.ReadFrame)
	return frameReadResult(raw, err)
}

func frameReadResult(raw []byte, err error) ([]byte, error) {
	var size *transport.FrameSizeError
	switch {
	case err == nil:
		return raw, nil
	case errors.As(err, &size):
		return nil, refusalCode(transport.ProtocolCodeFrameTooLarge)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrClosedPipe):
		return nil, io.EOF
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, err
	default:
		return nil, refusalCode(transport.ProtocolCodeInvalidMessage)
	}
}

func (s *sessionFrames) write(ctx context.Context, frame any) error {
	return s.writeChecked(ctx, frame, nil)
}

func (s *sessionFrames) writeChecked(ctx context.Context, frame any, admit func() error) error {
	refused, err := frameOperation(ctx, s, func() (error, error) {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if admit != nil {
			if err := admit(); err != nil {
				return err, nil
			}
		}
		return nil, s.writer.WriteFrame(frame)
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return refusalCode(transport.ProtocolCodeInvalidMessage)
	}
	if err != nil {
		return err
	}
	return refused
}

func (s *sessionFrames) readRequest(ctx context.Context) (transport.Request, error) {
	raw, err := s.read(ctx)
	if err != nil {
		return transport.Request{}, err
	}
	var envelope struct {
		transport.Request
		Deadline json.RawMessage `json:"deadline"`
	}
	if err := jsonstrict.Decode(raw, &envelope, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes)); err != nil {
		var strict *jsonstrict.Error
		switch {
		case !json.Valid(raw):
			return transport.Request{}, refusalCode(transport.ProtocolCodeInvalidMessage)
		case errors.As(err, &strict) && (strict.Path == "$.params" || strings.HasPrefix(strict.Path, "$.params.") || strings.HasPrefix(strict.Path, "$.params[")):
			// Structural errors below params can be rejected here without
			// reflecting an ID from an envelope that failed validation.
			return transport.Request{}, refusalCode(transport.ProtocolCodeInvalid)
		default:
			return transport.Request{}, refusalCode(transport.ProtocolCodeInvalidRequest)
		}
	}
	if envelope.Type != transport.TypeRequest || !validRequestID(envelope.RequestID) {
		return transport.Request{}, refusalCode(transport.ProtocolCodeInvalidRequest)
	}
	if envelope.Component != daemonComponent || len(envelope.Deadline) != 0 {
		return transport.Request{}, s.refuse(ctx, envelope.RequestID, transport.ProtocolCodeInvalidRequest)
	}
	return envelope.Request, nil
}

func validRequestID(id string) bool {
	return len(id) > 0 && len(id) <= 128 && strings.IndexFunc(id, func(r rune) bool {
		return !asciiAlphanumeric(r) && !strings.ContainsRune("._:-", r)
	}) == -1
}

func (s *sessionFrames) reply(ctx context.Context, id string, result json.RawMessage) error {
	return s.write(ctx, transport.Response{Type: transport.TypeResponse, RequestID: id, Result: result})
}

func (s *sessionFrames) refuse(ctx context.Context, id, code string) error {
	refusal := safeRefusal(code)
	_ = s.write(ctx, transport.Response{Type: transport.TypeResponse, RequestID: id, Error: refusal})
	return refusal
}

func decodeFrame(raw []byte, into any) bool {
	return jsonstrict.Decode(raw, into, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes)) == nil
}

func decodeParams(raw json.RawMessage, into any, what string) error {
	return pluginproto.DecodeParams(raw, into, what)
}

func validPollResult(raw json.RawMessage) bool {
	var status struct {
		Ready    *bool `json:"ready"`
		HasGrant bool  `json:"has_grant"`
	}
	return decodeFrame(raw, &status) && status.Ready != nil
}
