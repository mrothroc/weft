package pluginadapter

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/storage"
)

type unsupportedAuditPatch struct {
	storage.TaskLifecycleUpdate
	audit storage.TaskLifecycleAudit
}

func (p unsupportedAuditPatch) LifecycleAudit() storage.TaskLifecycleAudit { return p.audit }

func TestPluginAdapterAuditedLifecycleRefusesBeforeRPC(t *testing.T) {
	// A zero adapter has no client/router: attempting any RPC would panic.
	var adapter StorageAdapter
	recorded := true
	got, err := adapter.UpdateTaskLifecycleWithAudit(context.Background(), "task", unsupportedAuditPatch{audit: storage.TaskLifecycleAudit{WriteStatusHistory: true, StatusHistoryRecorded: &recorded}})
	if got != nil || err == nil || !strings.Contains(err.Error(), "does not support atomic lifecycle history") || recorded {
		t.Fatalf("unsupported atomic operation: result=%v err=%v receipt=%t", got, err, recorded)
	}
}
