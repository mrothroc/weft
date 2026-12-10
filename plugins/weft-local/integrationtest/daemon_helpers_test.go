package integrationtest

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

type testExec struct{}

func (e *testExec) Execute(ctx context.Context, _ string, quest *executor.Quest) (<-chan executor.Event, error) {
	ch := make(chan executor.Event)
	close(ch)
	return ch, nil
}

func newTestRegistry(t *testing.T, configs []executor.ExecutorConfig) *executor.ExecutorRegistry {
	t.Helper()
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("test", func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		return &testExec{}, nil
	})
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}
	return reg
}

func callDaemonTool(t *testing.T, tool mcp.Tool, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = args

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle returned unexpected error: %v", err)
	}
	return result
}

func daemonResultText(t *testing.T, result *gomcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("result has no content")
	}
	return result.Content[0].(gomcp.TextContent).Text
}

type mockHydrator struct {
	title       string
	description string
}

func (m *mockHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	title := m.title
	if title == "" {
		title = "Test task"
	}
	return &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          taskID,
			Title:       title,
			Description: m.description,
		},
	}, nil
}

type mockEnqueuer struct {
	lastReq mcp.EnqueueRequest
	err     error
}

func (m *mockEnqueuer) SubmitTask(_ context.Context, req mcp.EnqueueRequest) error {
	m.lastReq = req
	return m.err
}

type enqueueTestUploader struct {
	called      bool
	taskID      string
	projectRoot string
	result      *daemonproto.WorkspaceUploadResult
	err         error
}

func (m *enqueueTestUploader) Upload(ctx context.Context, taskID, projectRoot string) (*daemonproto.WorkspaceUploadResult, error) {
	m.called = true
	m.taskID = taskID
	m.projectRoot = projectRoot
	return m.result, m.err
}

type enqueueTestEnqueuer struct {
	receiptRoot string
	lastReq     mcp.EnqueueRequest
	err         error
}

func (m *enqueueTestEnqueuer) SubmitTask(ctx context.Context, req mcp.EnqueueRequest) error {
	m.lastReq = req
	return m.err
}

type enqueueTestLocalQueue struct {
	specs []mcp.LocalQueueSpec
	err   error
}

func (m *enqueueTestLocalQueue) Enqueue(_ context.Context, spec mcp.LocalQueueSpec) error {
	if m.err != nil {
		return m.err
	}
	spec.TaskSpec = append([]byte(nil), spec.TaskSpec...)
	m.specs = append(m.specs, spec)
	return nil
}

type enqueueTestTaskCreator struct {
	lastProjectID string
	lastTitle     string
	counter       atomic.Int64
	err           error
}

func (m *enqueueTestTaskCreator) CreateTask(_ context.Context, projectID, title, description, priority string) (string, error) {
	m.lastProjectID = projectID
	m.lastTitle = title
	if m.err != nil {
		return "", m.err
	}
	id := m.counter.Add(1)
	return fmt.Sprintf("%d", 1234567890+id), nil
}

func newTestTaskCreator() *enqueueTestTaskCreator {
	return &enqueueTestTaskCreator{}
}

func newAdhocDaemonTool(t *testing.T, reg *executor.ExecutorRegistry, deps mcp.DaemonToolDeps) *mcp.DaemonTool {
	if deps.ProjectRoot == "" {
		deps.ProjectRoot = t.TempDir()
	}
	if deps.TaskCreator == nil {
		deps.TaskCreator = newTestTaskCreator()
	}
	return newReceiptFixtureTool(t, reg, deps)
}

func newQueueBackedDaemonToolWithDeps(t *testing.T, reg *executor.ExecutorRegistry, deps mcp.DaemonToolDeps) (*mcp.DaemonTool, *enqueueTestLocalQueue) {
	t.Helper()

	localQueue := &enqueueTestLocalQueue{}
	if deps.LocalEnqueuer == nil {
		deps.LocalEnqueuer = receiptLocalQueue(t, reg, localQueue, deps)
	}

	return newAdhocDaemonTool(t, reg, deps), localQueue
}

type sessionFakeBeginner struct {
	beginCalls atomic.Int32
	endCalls   atomic.Int32
	lastBegin  atomic.Pointer[mcp.WorkSessionBegin]
	lastEnd    atomic.Value
	lastEndID  atomic.Value
	beginErr   error
	endErr     error
	counter    atomic.Int64
}

func (f *sessionFakeBeginner) BeginWorkSession(_ context.Context, p mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	f.beginCalls.Add(1)
	pCopy := p
	f.lastBegin.Store(&pCopy)
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	id := "sess-" + itoa(f.counter.Add(1))
	return &mcp.WorkSessionRecord{ID: id}, nil
}

func (f *sessionFakeBeginner) EndWorkSession(_ context.Context, id string, status string) error {
	f.endCalls.Add(1)
	f.lastEnd.Store(status)
	f.lastEndID.Store(id)
	if f.endErr != nil {
		return f.endErr
	}
	return nil
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func newTestProcessResolver(t *testing.T) *process.ProcessResolver {
	t.Helper()
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"software-engineering":      workflows.MustRead("software-engineering"),
		"simple-pipeline":           workflows.MustRead("simple-pipeline"),
		fixture.DeliveryProcessName: fixture.DeliveryProcessYAML,
	})
	resolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("failed to create process resolver: %v", err)
	}
	return resolver
}
