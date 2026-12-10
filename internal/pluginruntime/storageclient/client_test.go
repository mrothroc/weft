package storageclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/internal/plugin"
)

type fakeRouter struct {
	resp *plugin.Response
	err  error
	req  *plugin.Request
}

func (r *fakeRouter) RouteStorage(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	r.req = req
	if r.err != nil {
		return nil, r.err
	}
	return r.resp, nil
}

func TestMapProtocolError(t *testing.T) {
	// MapProtocolError maps ONLY the semantic protocol codes. HTTP_* status
	// strings are transport artifacts that the transport layer normalizes
	// before this domain-layer mapper ever sees them; they must NOT be
	// special-cased here.
	cases := []struct {
		code string
		want error
	}{
		{code: "NOT_FOUND", want: apperrors.ErrNotFound},
		{code: "CONFLICT", want: apperrors.ErrConflict},
		{code: "INVALID_PARAMS", want: apperrors.ErrInvalid},
		{code: "UNAUTHORIZED", want: apperrors.ErrUnauthorized},
		{code: "FORBIDDEN", want: apperrors.ErrForbidden},
	}

	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			got := MapProtocolError(&plugin.ProtocolError{Code: tc.code, Message: "wire message"})
			if !errors.Is(got, tc.want) {
				t.Fatalf("MapProtocolError(%q) = %v, want errors.Is(_, %v)", tc.code, got, tc.want)
			}
		})
	}

	// HTTP_* artifacts must fall through to the default (raw ProtocolError),
	// proving the mapper no longer carries transport wire detail.
	for _, code := range []string{"HTTP_404", "HTTP_409", "HTTP_400", "HTTP_422", "HTTP_401", "HTTP_403"} {
		t.Run("http_artifact_not_special_cased/"+code, func(t *testing.T) {
			in := &plugin.ProtocolError{Code: code, Message: "wire message"}
			got := MapProtocolError(in)
			var pe *plugin.ProtocolError
			if !errors.As(got, &pe) || pe != in {
				t.Fatalf("MapProtocolError(%q) = %v, want raw *plugin.ProtocolError (HTTP_* must not be mapped)", code, got)
			}
		})
	}

	t.Run("default returns protocol error", func(t *testing.T) {
		want := &plugin.ProtocolError{Code: "UNKNOWN", Message: "unknown error"}
		got := MapProtocolError(want)
		var pe *plugin.ProtocolError
		if !errors.As(got, &pe) {
			t.Fatalf("MapProtocolError(default) = %T, want *plugin.ProtocolError", got)
		}
		if pe != want {
			t.Fatalf("MapProtocolError(default) returned %p, want %p", pe, want)
		}
	})
}

func TestSendListAndDecode(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
	}{
		{name: "items envelope", raw: json.RawMessage(`{"items":[{"id":"a"},{"id":"b"}],"pagination":{"total":2}}`)},
		{name: "data envelope", raw: json.RawMessage(`{"data":[{"id":"a"},{"id":"b"}]}`)},
		{name: "bare array", raw: json.RawMessage(`[{"id":"a"},{"id":"b"}]`)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := &fakeRouter{resp: &plugin.Response{Result: tc.raw}}
			client := New(router)

			var got []struct {
				ID string `json:"id"`
			}
			if err := client.SendListAndDecode(context.Background(), "list", map[string]string{"entity": "generic"}, &got); err != nil {
				t.Fatalf("SendListAndDecode: %v", err)
			}
			if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
				t.Fatalf("decoded list = %+v, want ids a,b", got)
			}
			if router.req == nil || router.req.Component != "storage" || router.req.Method != "list" || router.req.Type != plugin.TypeRequest {
				t.Fatalf("request = %+v, want storage/list request", router.req)
			}
		})
	}
}

func TestSendMarshalError(t *testing.T) {
	client := New(&fakeRouter{resp: &plugin.Response{Result: json.RawMessage(`null`)}})
	_, err := client.Send(context.Background(), "create", make(chan int))
	if err == nil {
		t.Fatal("Send returned nil error, want marshal error")
	}
	if !strings.Contains(err.Error(), "marshaling storage request") {
		t.Fatalf("error = %v, want marshaling storage request wrapper", err)
	}
}

func TestSendAndDecodeError(t *testing.T) {
	client := New(&fakeRouter{resp: &plugin.Response{Result: json.RawMessage(`{"id":`)}})

	var dest map[string]string
	err := client.SendAndDecode(context.Background(), "get", map[string]string{"id": "x"}, &dest)
	if err == nil {
		t.Fatal("SendAndDecode returned nil error, want decode error")
	}
	if !strings.Contains(err.Error(), "decoding storage response") {
		t.Fatalf("error = %v, want decoding storage response wrapper", err)
	}
}

func TestSendResponseErrorPassthrough(t *testing.T) {
	want := &plugin.ProtocolError{Code: "UNKNOWN_STORAGE_ERROR", Message: "unexpected"}
	client := New(&fakeRouter{resp: &plugin.Response{Error: want}})

	_, err := client.Send(context.Background(), "get", nil)
	if err == nil {
		t.Fatal("Send returned nil error, want protocol error")
	}
	var pe *plugin.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("error = %T %v, want *plugin.ProtocolError", err, err)
	}
	if pe != want {
		t.Fatalf("protocol error = %p, want %p", pe, want)
	}
}

func TestSendWrappedTransportProtocolError(t *testing.T) {
	protocolErr := &plugin.ProtocolError{Code: "FORBIDDEN", Message: "denied"}
	client := New(&fakeRouter{err: fmt.Errorf("transport retry failed: %w", protocolErr)})

	_, err := client.Send(context.Background(), "get", nil)
	if err == nil {
		t.Fatal("Send returned nil error, want mapped protocol error")
	}
	if !errors.Is(err, apperrors.ErrForbidden) {
		t.Fatalf("error = %v, want errors.Is(_, ErrForbidden)", err)
	}
}

func TestRouteReturnsRawProtocolError(t *testing.T) {
	want := &plugin.ProtocolError{Code: "HTTP_404", Message: "missing"}
	client := New(&fakeRouter{resp: &plugin.Response{Error: want}})

	result, got, err := client.Route(context.Background(), "get", nil)
	if err != nil {
		t.Fatalf("Route transport error = %v", err)
	}
	if result != nil {
		t.Fatalf("Route result = %s, want nil", result)
	}
	if got != want {
		t.Fatalf("Route protocol error = %p, want %p", got, want)
	}
}
