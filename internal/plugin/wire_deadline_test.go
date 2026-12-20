package plugin

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

func decodeWireDeadline(t *testing.T, data []byte) string {
	t.Helper()
	var frame struct {
		Deadline string `json:"deadline"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("decode frame: %v", err)
	}
	return frame.Deadline
}

func mustDeadlineContext(t *testing.T, deadline time.Time) context.Context {
	t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	t.Cleanup(cancel)
	return ctx
}

func TestWireDeadlineOnlyTightensTheWireDeadline(t *testing.T) {
	base := time.Now().UTC().Add(time.Hour)
	carriedEarlier := time.Now().UTC().Add(30 * time.Minute)
	carriedLater := time.Now().UTC().Add(2 * time.Hour)

	for _, tc := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{
			name: "no carrier",
			ctx:  mustDeadlineContext(t, base),
			want: timefmt.Format(base),
		},
		{
			name: "carried earlier",
			ctx:  WithWireDeadline(mustDeadlineContext(t, base), carriedEarlier),
			want: timefmt.Format(carriedEarlier),
		},
		{
			name: "carried later",
			ctx:  WithWireDeadline(mustDeadlineContext(t, base), carriedLater),
			want: timefmt.Format(base),
		},
		{
			name: "no context deadline",
			ctx:  WithWireDeadline(context.Background(), carriedEarlier),
			want: timefmt.Format(carriedEarlier),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := prepareStdioRequest(tc.ctx, &Request{
				Type:      TypeRequest,
				Component: "example",
				Method:    "invoke",
				Params:    json.RawMessage(`{}`),
			})
			if err != nil {
				t.Fatalf("prepareStdioRequest: %v", err)
			}
			if got := decodeWireDeadline(t, data); got != tc.want {
				t.Fatalf("wire deadline = %q; want %q", got, tc.want)
			}
		})
	}
}
