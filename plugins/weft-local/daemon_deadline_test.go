package weftlocal

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestDaemonEnqueueDeadlineTimeout(t *testing.T) {
	p := testPlugin(t)
	// The deadline refusal also applies to the required guarded ingress.
	envelope, _ := guardedPluginAdmission(t, p, "engine")
	params := mustMarshal(t, envelope)
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	_, err := p.HandleComponentRequest(ctx, daemonproto.ComponentDaemon, daemonproto.MethodEnqueue, params)
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != transport.ProtocolCodeTimeout {
		t.Errorf("late enqueue error=%v want ProtocolCodeTimeout", err)
	}
	db, err := p.sqliteDB()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("late enqueue committed %d rows", count)
	}
}
