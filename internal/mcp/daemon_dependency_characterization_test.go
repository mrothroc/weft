package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

func characterizationMCPIsolation(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HOME", "WEFT_HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "TMPDIR"} {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, dir)
	}
	t.Setenv("WEFT_DB", "")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
}

type characterizationWorkerPort struct {
	rows  []ListedWorkerRow
	err   error
	calls []string
	tag   string
}

func (p *characterizationWorkerPort) ListRows(context.Context) ([]ListedWorkerRow, error) {
	p.calls = append(p.calls, "rows")
	return p.rows, p.err
}
func (p *characterizationWorkerPort) ListWorkers(context.Context) ([]WorkerInfo, error) {
	p.calls = append(p.calls, "workers")
	infos := make([]WorkerInfo, 0, len(p.rows))
	for _, row := range p.rows {
		infos = append(infos, row.Info)
	}
	return infos, p.err
}
func (p *characterizationWorkerPort) ListQueuedTasks(context.Context) ([]QueuedTaskInfo, error) {
	p.calls = append(p.calls, "queue")
	return []QueuedTaskInfo{{TaskID: p.tag}}, p.err
}
func (p *characterizationWorkerPort) CancelTask(_ context.Context, id string) error {
	p.calls = append(p.calls, "cancel:"+id)
	return p.err
}
func (p *characterizationWorkerPort) RequeueTask(_ context.Context, id string) error {
	p.calls = append(p.calls, "requeue:"+id)
	return p.err
}
func characterizationWorkerRow(id, source string) ListedWorkerRow {
	return ListedWorkerRow{Info: WorkerInfo{WorkerID: id, Source: source, Status: "online"}, Source: source}
}
func characterizationToolResult(t *testing.T, tool Tool, args map[string]any) (*gomcp.CallToolResult, map[string]json.RawMessage) {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = args
	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || len(result.Content) == 0 {
		t.Fatal("missing tool result")
	}
	text, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content %T", result.Content[0])
	}
	var body map[string]json.RawMessage
	if !result.IsError {
		if err := json.Unmarshal([]byte(text.Text), &body); err != nil {
			t.Fatal(err)
		}
	}
	return result, body
}

func TestDaemonDependencyResolutionCharacterization_OverrideFields(t *testing.T) {
	characterizationMCPIsolation(t)
	for mask := 0; mask < 8; mask++ {
		t.Run(fmt.Sprintf("lister=%t/admin=%t/querier=%t", mask&1 != 0, mask&2 != 0, mask&4 != 0), func(t *testing.T) {
			configuredRow := ListedWorkerRow{
				Info:     WorkerInfo{WorkerID: "configured:engine", Source: SourceConfigured, Engines: []string{"engine"}},
				Source:   SourceConfigured,
				Executor: &ExecutorSummary{Name: "engine", Adapter: "test", Model: "model"},
			}
			local := &characterizationWorkerPort{rows: []ListedWorkerRow{characterizationWorkerRow("L", SourceLocal), configuredRow}}
			remote := &characterizationWorkerPort{rows: []ListedWorkerRow{characterizationWorkerRow("R", SourceRemote)}}
			admin := &characterizationWorkerPort{tag: "A"}
			compat := &characterizationWorkerPort{tag: "C", rows: []ListedWorkerRow{characterizationWorkerRow("C", SourceCloud)}}
			deps := DaemonToolDeps{}
			if mask&1 != 0 {
				deps.WorkerLister = NewCompositeWorkerLister(local, remote)
			}
			if mask&2 != 0 {
				deps.QueueAdmin = admin
			}
			if mask&4 != 0 {
				characterizationSupplyDeprecatedQuerier(&deps, compat)
			}
			tool := NewDaemonToolWithDeps(nil, deps)
			worker := NewWorkerToolWithDeps(nil, deps, nil)
			result, body := characterizationToolResult(t, worker, map[string]any{"action": "list", "view": "execution"})
			lanes := tool.WorkerLaneSnapshotter()
			if mask&1 == 0 {
				if !result.IsError {
					t.Fatal("nil lister must refuse")
				}
				if lanes != nil {
					t.Fatal("nil lister must leave dispatch guidance without a snapshotter")
				}
			} else {
				if result.IsError {
					t.Fatal("configured lister refused")
				}
				var workers []WorkerInfo
				var configured []ExecutorSummary
				if err := json.Unmarshal(body["workers"], &workers); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(body["configured_executors"], &configured); err != nil {
					t.Fatal(err)
				}
				var ids []string
				for _, worker := range workers {
					ids = append(ids, worker.WorkerID)
				}
				want := []string{"L", "R"}
				if !reflect.DeepEqual(configured, []ExecutorSummary{{Name: "engine", Adapter: "test", Model: "model"}}) {
					t.Fatalf("configured summaries = %+v", configured)
				}
				if !reflect.DeepEqual(ids, want) {
					t.Fatalf("workers = %v, want %v", ids, want)
				}
				if lanes == nil {
					t.Fatal("configured lister must supply dispatch guidance")
				}
				wantLanes := WorkerLaneSnapshot{LocalEngines: []string{"engine"}, RemoteOnline: 1}
				if got := lanes.Snapshot(t.Context()); !reflect.DeepEqual(got, wantLanes) {
					t.Fatalf("dispatch guidance lanes = %+v, want %+v", got, wantLanes)
				}
			}
			result, body = characterizationToolResult(t, tool, map[string]any{"action": "queue", "task_id": "probe"})
			if mask&2 == 0 {
				if !result.IsError {
					t.Fatal("nil admin must refuse")
				}
			} else {
				if result.IsError {
					t.Fatal("configured admin refused")
				}
				var queued []QueuedTaskInfo
				if err := json.Unmarshal(body["tasks"], &queued); err != nil {
					t.Fatal(err)
				}
				want := "A"
				if len(queued) != 1 || queued[0].TaskID != want {
					t.Fatalf("queue = %+v, want %s", queued, want)
				}
				for _, action := range []string{"cancel", "requeue"} {
					r, _ := characterizationToolResult(t, tool, map[string]any{"action": action, "task_id": "probe"})
					if r.IsError {
						t.Fatalf("%s refused", action)
					}
				}
				selected := admin
				var adminCalls []string
				for _, call := range selected.calls {
					if call != "workers" && call != "rows" {
						adminCalls = append(adminCalls, call)
					}
				}
				if !reflect.DeepEqual(adminCalls, []string{"queue", "cancel:probe", "requeue:probe"}) {
					t.Fatalf("selected admin calls = %v", adminCalls)
				}
			}
			if len(compat.calls) != 0 {
				t.Fatal("removed compatibility role replaced explicit ports")
			}
		})
	}
}

func TestDaemonDependencyResolutionCharacterization_CompositePartialFailure(t *testing.T) {
	characterizationMCPIsolation(t)
	sentinel := errors.New("remote auth refused")
	configured := ListedWorkerRow{Info: WorkerInfo{WorkerID: "configured:engine", Source: SourceConfigured, Engines: []string{"engine"}}, Source: SourceConfigured, Executor: &ExecutorSummary{Name: "engine", Adapter: "test", Model: "model"}}
	localRow := characterizationWorkerRow("duplicate", SourceLocal)
	local := &characterizationWorkerPort{rows: []ListedWorkerRow{localRow, configured}}
	remote := &characterizationWorkerPort{err: sentinel}
	rows, err := NewCompositeWorkerLister(local, remote).ListRows(context.Background())
	if err != nil || !reflect.DeepEqual(rows, local.rows) {
		t.Fatalf("partial failure rows=%+v err=%v", rows, err)
	}
	remote.err = nil
	remote.rows = []ListedWorkerRow{characterizationWorkerRow("duplicate", SourceCloud), characterizationWorkerRow("remote", SourceRemote)}
	rows, err = NewCompositeWorkerLister(local, remote).ListRows(context.Background())
	want := append(append([]ListedWorkerRow{}, local.rows...), remote.rows[1])
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("first-seen ordering/summaries: rows=%+v err=%v", rows, err)
	}
	for _, emptyFirst := range []bool{false, true} {
		remote.err = sentinel
		members := []WorkerLister{remote}
		if emptyFirst {
			members = append([]WorkerLister{&characterizationWorkerPort{}}, members...)
		}
		rows, err = NewCompositeWorkerLister(members...).ListRows(context.Background())
		if len(rows) != 0 || !errors.Is(err, sentinel) {
			t.Fatalf("no successful rows: rows=%v err=%v", rows, err)
		}
	}
}

// Kept as the injection seam for the compiling override-restoration mutation.
// The removed dependency has no role; the mutation must supply it here as well.
func characterizationSupplyDeprecatedQuerier(_ *DaemonToolDeps, _ WorkerQuerier) {}
