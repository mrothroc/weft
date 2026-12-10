//go:build unix

package pluginserver

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

type schedulerCredentialLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *schedulerCredentialLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
func (l *schedulerCredentialLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestSchedulerProducer_WorkerCredentialChannel(t *testing.T) {
	for _, present := range []bool{false, true} {
		name := "absent"
		if present {
			name = "present"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("WEFT_TASK_TOKEN", "")
			f, b, lease := schedulerParityLease(t)
			token := ""
			if present {
				token = "isolated-worker-credential-value"
			}
			lease.TaskToken = token
			script := "#!/bin/sh\ncat >/dev/null\nif [ \"${WEFT_TASK_TOKEN:-}\" != \"" + token + "\" ]; then echo credential-channel-mismatch >&2; exit 1; fi\nprintf 'credential environment verified'\n"
			engine, record := schedulerCLIEngine(t, b, script)
			logs := &schedulerCredentialLog{}
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
			defer slog.SetDefault(previous)
			if _, e := schedulerRunLease(t.Context(), schedulerExecutionRunner(t, b, engine, &schedulerParityGates{calls: 1}, f.store.WorkflowProjectRoot()), b, lease); e != nil {
				t.Fatal(e)
			}
			record.mu.Lock()
			defer record.mu.Unlock()
			if len(record.quests) != 1 {
				t.Fatalf("credential control engine attempts=%d", len(record.quests))
			}
			if present {
				for _, p := range record.quests {
					if bytes.Contains(p, []byte(token)) {
						t.Error("credential leaked to serialized engine spec")
					}
				}
				for _, p := range record.prompts {
					if strings.Contains(p, token) {
						t.Error("credential leaked to rendered prompt")
					}
				}
				if strings.Contains(logs.String(), token) {
					t.Error("credential leaked to runtime log")
				}
				var frozen []byte
				if e := f.store.DB().QueryRow("SELECT task_spec FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&frozen); e != nil {
					t.Fatal(e)
				}
				if bytes.Contains(frozen, []byte(token)) {
					t.Error("credential leaked to durable task spec")
				}
				var receipt []byte
				if e := f.store.DB().QueryRow("SELECT receipt FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&receipt); e != nil {
					t.Fatal(e)
				}
				if bytes.Contains(receipt, []byte(token)) {
					t.Error("credential leaked to public feedback")
				}
			}
			t.Logf("CREDENTIAL_CONTROL present=%v engine_attempts=1 child_environment_verified=true", present)
		})
	}
}
