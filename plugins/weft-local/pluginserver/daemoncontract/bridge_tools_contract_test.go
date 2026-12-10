package daemoncontract_test

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func doRequest(t *testing.T, writer *transport.Writer, reader *transport.Reader, component, method string, params any) transport.Response {
	t.Helper()

	paramsBytes, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	reqID := component + "." + method + "-" + t.Name()
	if err := writer.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: component,
		Method:    method,
		Params:    json.RawMessage(paramsBytes),
		RequestID: reqID,
	}); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}

	frame, err := reader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	var resp transport.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal response: %v", err)
	}
	if resp.RequestID != reqID {
		t.Fatalf("RequestID mismatch: got %q want %q", resp.RequestID, reqID)
	}
	return resp
}

func withServer(t *testing.T, fn func(writer *transport.Writer, reader *transport.Reader)) {
	t.Helper()

	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	server := testServer(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Serve(context.Background(), pluginIn, pluginOut)
	}()

	hostWriter := transport.NewWriter(hostOut)
	hostReader := transport.NewReader(hostIn)

	if err := hostWriter.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		t.Fatalf("WriteFrame init: %v", err)
	}

	frame, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame init response: %v", err)
	}
	var initResp transport.InitResponse
	if err := json.Unmarshal(frame, &initResp); err != nil {
		t.Fatalf("Unmarshal InitResponse: %v", err)
	}
	if initResp.Type != transport.TypeInitResponse {
		t.Fatalf("init response type = %q, want %q", initResp.Type, transport.TypeInitResponse)
	}

	defer func() {
		_ = hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown})
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Serve error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("server did not shut down")
		}
	}()

	fn(hostWriter, hostReader)
}

func TestContractProject_CRUD(t *testing.T) {
	t.Parallel()
	withServer(t, func(writer *transport.Writer, reader *transport.Reader) {
		createResp := doRequest(t, writer, reader, "projects", "create", map[string]any{
			"name":        "proj-contract-test",
			"description": "test project",
		})
		created := resultObject(t, createResp)
		projectID := stringField(t, created, "id")
		if got := stringField(t, created, "name"); got != "proj-contract-test" {
			t.Fatalf("created name = %q, want %q", got, "proj-contract-test")
		}

		updateResp := doRequest(t, writer, reader, "projects", "update", map[string]any{
			"id":   projectID,
			"name": "proj-contract-updated",
		})
		requireNoError(t, updateResp)

		getResp := doRequest(t, writer, reader, "projects", "get", map[string]any{"id": projectID})
		got := resultObject(t, getResp)
		if name := stringField(t, got, "name"); name != "proj-contract-updated" {
			t.Fatalf("got name = %q, want %q", name, "proj-contract-updated")
		}

		deleteResp := doRequest(t, writer, reader, "projects", "delete", map[string]any{"id": projectID})
		deleted := resultObject(t, deleteResp)
		if ok := boolField(t, deleted, "deleted"); !ok {
			t.Fatalf("deleted = false, want true")
		}

		missingResp := doRequest(t, writer, reader, "projects", "get", map[string]any{"id": projectID})
		requireErrorCode(t, missingResp, "NOT_FOUND")
	})
}

func TestContractToolsHandle_NoActionInterchangeInjection(t *testing.T) {
	t.Parallel()
	withServer(t, func(writer *transport.Writer, reader *transport.Reader) {
		output := filepath.Join(t.TempDir(), "export.json")
		resp := doRequest(t, writer, reader, "tools", "handle", map[string]any{
			"tool": "export",
			"arguments": map[string]any{
				"output": output,
			},
		})
		requireNoError(t, resp)
		var result struct {
			Exported int    `json:"exported"`
			Path     string `json:"path"`
		}
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			t.Fatalf("unmarshal export result: %v; result=%s", err, resp.Result)
		}
		if result.Path != output {
			t.Fatalf("path = %q, want %q", result.Path, output)
		}
	})
}

func TestContractToolsHandle_ProjectsMissingActionStillFails(t *testing.T) {
	t.Parallel()
	withServer(t, func(writer *transport.Writer, reader *transport.Reader) {
		resp := doRequest(t, writer, reader, "tools", "handle", map[string]any{
			"tool": "projects",
			"arguments": map[string]any{
				"name": "missing action",
			},
		})
		requireErrorCode(t, resp, "INVALID_PARAMS")
	})
}

func TestContractTask_CRUD(t *testing.T) {
	t.Parallel()
	withServer(t, func(writer *transport.Writer, reader *transport.Reader) {
		projectID := createProject(t, writer, reader, "task-contract-project")

		createResp := doRequest(t, writer, reader, "tasks", "create", map[string]any{
			"project_id": projectID,
			"name":       "task-contract-test",
			"priority":   "medium",
		})
		created := resultObject(t, createResp)
		taskID := stringField(t, created, "id")

		getResp := doRequest(t, writer, reader, "tasks", "get", map[string]any{"id": taskID})
		got := resultObject(t, getResp)
		if name := stringField(t, got, "name"); name != "task-contract-test" {
			t.Fatalf("got name = %q, want %q", name, "task-contract-test")
		}

		updateResp := doRequest(t, writer, reader, "tasks", "update", map[string]any{
			"id":   taskID,
			"name": "task-contract-updated",
		})
		requireNoError(t, updateResp)

		getResp = doRequest(t, writer, reader, "tasks", "get", map[string]any{"id": taskID})
		got = resultObject(t, getResp)
		if name := stringField(t, got, "name"); name != "task-contract-updated" {
			t.Fatalf("got name = %q, want %q", name, "task-contract-updated")
		}

		deleteResp := doRequest(t, writer, reader, "tasks", "delete", map[string]any{"id": taskID})
		deleted := resultObject(t, deleteResp)
		if ok := boolField(t, deleted, "deleted"); !ok {
			t.Fatalf("deleted = false, want true")
		}

		missingResp := doRequest(t, writer, reader, "tasks", "get", map[string]any{"id": taskID})
		requireErrorCode(t, missingResp, "NOT_FOUND")
	})
}

func TestContractRelease_CRUD(t *testing.T) {
	t.Parallel()
	withServer(t, func(writer *transport.Writer, reader *transport.Reader) {
		projectID := createProject(t, writer, reader, "release-contract-project")

		createResp := doRequest(t, writer, reader, "releases", "create", map[string]any{
			"project_id": projectID,
			"name":       "v1.0-contract",
		})
		created := resultObject(t, createResp)
		releaseID := stringField(t, created, "id")

		getResp := doRequest(t, writer, reader, "releases", "get", map[string]any{"id": releaseID})
		got := resultObject(t, getResp)
		if name := stringField(t, got, "name"); name != "v1.0-contract" {
			t.Fatalf("got name = %q, want %q", name, "v1.0-contract")
		}

		updateResp := doRequest(t, writer, reader, "releases", "update", map[string]any{
			"id":          releaseID,
			"description": "updated desc",
		})
		requireNoError(t, updateResp)

		getResp = doRequest(t, writer, reader, "releases", "get", map[string]any{"id": releaseID})
		got = resultObject(t, getResp)
		if desc := stringField(t, got, "description"); desc != "updated desc" {
			t.Fatalf("got description = %q, want %q", desc, "updated desc")
		}

		deleteResp := doRequest(t, writer, reader, "releases", "delete", map[string]any{"id": releaseID})
		deleted := resultObject(t, deleteResp)
		if ok := boolField(t, deleted, "deleted"); !ok {
			t.Fatalf("deleted = false, want true")
		}

		missingResp := doRequest(t, writer, reader, "releases", "get", map[string]any{"id": releaseID})
		requireErrorCode(t, missingResp, "NOT_FOUND")
	})
}

func TestContractDesign_CRUD(t *testing.T) {
	t.Parallel()
	withServer(t, func(writer *transport.Writer, reader *transport.Reader) {
		projectID := createProject(t, writer, reader, "design-contract-project")
		taskID := createTask(t, writer, reader, projectID, "design-contract-task")

		contentV1 := designContent("v1")
		createResp := doRequest(t, writer, reader, "designs", "create", testfixture.DesignInput(map[string]any{"task_id": taskID, "agent_id": "contract-author"}, contentV1))
		created := resultObject(t, createResp)
		designID := stringField(t, created, "id")

		getResp := doRequest(t, writer, reader, "designs", "get", map[string]any{"id": designID})
		got := resultObject(t, getResp)
		if want, content := testfixture.CanonicalDesign(contentV1), stringField(t, got, "content"); content != want {
			t.Fatalf("got content = %q, want %q", content, want)
		}

		contentV2 := designContent("v2")
		updateResp := doRequest(t, writer, reader, "designs", "update", testfixture.DesignInput(map[string]any{"id": designID}, contentV2))
		requireNoError(t, updateResp)

		getResp = doRequest(t, writer, reader, "designs", "get", map[string]any{"id": designID})
		got = resultObject(t, getResp)
		if want, content := testfixture.CanonicalDesign(contentV2), stringField(t, got, "content"); content != want {
			t.Fatalf("got content = %q, want %q", content, want)
		}

		deleteResp := doRequest(t, writer, reader, "designs", "delete", map[string]any{"id": designID})
		deleted := resultObject(t, deleteResp)
		if ok := boolField(t, deleted, "deleted"); !ok {
			t.Fatalf("deleted = false, want true")
		}

		missingResp := doRequest(t, writer, reader, "designs", "get", map[string]any{"id": designID})
		requireErrorCode(t, missingResp, "NOT_FOUND")
	})
}

func createProject(t *testing.T, writer *transport.Writer, reader *transport.Reader, name string) string {
	t.Helper()

	resp := doRequest(t, writer, reader, "projects", "create", map[string]any{
		"name":        name,
		"description": "contract fixture",
	})
	return stringField(t, resultObject(t, resp), "id")
}

func createTask(t *testing.T, writer *transport.Writer, reader *transport.Reader, projectID, title string) string {
	t.Helper()

	resp := doRequest(t, writer, reader, "tasks", "create", map[string]any{
		"project_id": projectID,
		"name":       title,
		"priority":   "medium",
	})
	return stringField(t, resultObject(t, resp), "id")
}

func designContent(version string) string {
	return "<problem_analysis>design content " + version + "</problem_analysis>" +
		"<proposed_solution>solution " + version + "</proposed_solution>" +
		"<implementation_plan>plan " + version + "</implementation_plan>" +
		"<technical_decisions>decisions " + version + "</technical_decisions>" +
		"<testing_strategy>tests " + version + "</testing_strategy>" +
		"<risk_assessment>risks " + version + "</risk_assessment>"
}

func requireNoError(t *testing.T, resp transport.Response) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
}

func requireErrorCode(t *testing.T, resp transport.Response, code string) {
	t.Helper()
	if resp.Error == nil {
		t.Fatalf("expected error code %q, got nil result=%s", code, resp.Result)
	}
	if resp.Error.Code != code {
		t.Fatalf("error code = %q, want %q (message=%q)", resp.Error.Code, code, resp.Error.Message)
	}
}

func resultObject(t *testing.T, resp transport.Response) map[string]json.RawMessage {
	t.Helper()
	requireNoError(t, resp)

	var result map[string]json.RawMessage
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result object: %v; result=%s", err, resp.Result)
	}
	return result
}

func stringField(t *testing.T, result map[string]json.RawMessage, name string) string {
	t.Helper()

	raw, ok := result[name]
	if !ok {
		t.Fatalf("result missing %q field: %v", name, result)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("unmarshal %q as string: %v", name, err)
	}
	return value
}

func boolField(t *testing.T, result map[string]json.RawMessage, name string) bool {
	t.Helper()

	raw, ok := result[name]
	if !ok {
		t.Fatalf("result missing %q field: %v", name, result)
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("unmarshal %q as bool: %v", name, err)
	}
	return value
}
