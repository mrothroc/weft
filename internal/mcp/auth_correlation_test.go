//go:build darwin || linux

package mcp_test

import (
	"context"
	"encoding/json"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/plugin"
)

type authCorrelationDeadlineContext struct{ context.Context }

func (c authCorrelationDeadlineContext) Value(any) any { return nil }
func (c authCorrelationDeadlineContext) Err() error {
	if context.Cause(c.Context) == context.DeadlineExceeded {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

const delayedAuthChild = `package main
import("encoding/json";"os"; wire "wefthq.dev/weft/core/plugin/transport")
func main(){
 if len(os.Args)<3{return}
 control,err:=os.Open(os.Args[1]);if err!=nil{return};defer control.Close()
 output,err:=os.OpenFile(os.Args[2],os.O_WRONLY,0);if err!=nil{return};defer output.Close()
 reader,writer:=wire.NewReader(os.Stdin),wire.NewWriter(os.Stdout)
 read:=func()(wire.Request,error){var req wire.Request;data,e:=reader.ReadFrame();if e==nil{e=json.Unmarshal(data,&req)};return req,e}
 a,err:=read();if err!=nil{return};_ = writer.WriteFrame(wire.Progress{Type:wire.TypeProgress,RequestID:a.RequestID,Message:"received"})
 b,err:=read();if err!=nil{return};_ = writer.WriteFrame(wire.Progress{Type:wire.TypeProgress,RequestID:b.RequestID,Message:"received"})
 _ = json.NewEncoder(output).Encode([]string{a.RequestID,b.RequestID})
 var release [1]byte
 if _,err=control.Read(release[:]);err!=nil{return}
 _ = writer.WriteFrame(wire.Response{Type:wire.TypeResponse,RequestID:a.RequestID,Result:json.RawMessage("{\"email\":\"a@example.test\",\"id_token\":\"session-a\"}")})
 _ = writer.WriteFrame(wire.Progress{Type:wire.TypeProgress,RequestID:b.RequestID,Message:"a-drained"})
 if _,err=control.Read(release[:]);err!=nil{return}
 _ = writer.WriteFrame(wire.Response{Type:wire.TypeResponse,RequestID:b.RequestID,Result:json.RawMessage("{\"email\":\"b@example.test\",\"id_token\":\"session-b\"}")})
 for{if _,err=reader.ReadFrame();err!=nil{return}}
}`

func awaitAuthSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("auth fixture barrier was not reached")
	}
}
func awaitAuthResult(t *testing.T, ch <-chan *gomcp.CallToolResult) *gomcp.CallToolResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("auth invocation did not finish")
		return nil
	}
}

func TestAuthDelayedResponseCannotSatisfyLaterInvocation(t *testing.T) {
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "main.go"), filepath.Join(dir, "fixture")
	if err := os.WriteFile(src, []byte(delayedAuthChild), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v %s", err, out)
	}
	if out, err := exec.Command(bin).CombinedOutput(); err != nil {
		t.Fatalf("warm fixture: %v %s", err, out)
	}
	inputPath, outputPath := filepath.Join(dir, "release"), filepath.Join(dir, "observations")
	for _, path := range []string{inputPath, outputPath} {
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	control, err := os.OpenFile(inputPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	observations, err := os.OpenFile(outputPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := plugin.NewStdioTransport(bin, inputPath, outputPath)
	if err = raw.Start(); err != nil {
		t.Fatal(err)
	}
	raw.StartReadLoop()
	t.Cleanup(func() { _ = control.Close(); _ = observations.Close(); _ = raw.Close() })
	tool := newTestAuthToolNil(t)
	tool.SetComponentRouter(newTestRouter(t, raw))
	aBase, cancelA := context.WithCancelCause(context.Background())
	defer cancelA(context.Canceled)
	aReceived, bReceived, aDrained := make(chan struct{}), make(chan struct{}), make(chan struct{})
	aCtx := plugin.WithProgress(authCorrelationDeadlineContext{aBase}, func(m string) {
		if m == "received" {
			close(aReceived)
		}
	})
	aResult := make(chan *gomcp.CallToolResult, 1)
	go func() {
		aResult <- callAuthToolWithContext(t, aCtx, tool, map[string]any{"action": "login", "token": "a"})
	}()
	awaitAuthSignal(t, aReceived)
	cancelA(context.DeadlineExceeded)
	if r := awaitAuthResult(t, aResult); !r.IsError || !strings.Contains(authResultText(t, r), context.DeadlineExceeded.Error()) {
		t.Fatalf("unanswered A did not time out: %s", authResultText(t, r))
	}
	bCtx := plugin.WithProgress(context.Background(), func(m string) {
		if m == "received" {
			close(bReceived)
		}
		if m == "a-drained" {
			close(aDrained)
		}
	})
	bResult := make(chan *gomcp.CallToolResult, 1)
	go func() {
		bResult <- callAuthToolWithContext(t, bCtx, tool, map[string]any{"action": "login", "token": "b"})
	}()
	awaitAuthSignal(t, bReceived)
	idsResult := make(chan struct {
		ids []string
		err error
	}, 1)
	go func() {
		var ids []string
		err := json.NewDecoder(observations).Decode(&ids)
		idsResult <- struct {
			ids []string
			err error
		}{ids, err}
	}()
	var ids []string
	select {
	case got := <-idsResult:
		if got.err != nil {
			t.Fatal(got.err)
		}
		ids = got.ids
	case <-time.After(3 * time.Second):
		t.Fatal("fixture did not report invocation IDs")
	}
	if _, err = control.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	// The reader processes A's late answer before the following progress frame.
	// With a reused ID, B can consume A's answer instead of remaining pending.
	select {
	case r := <-bResult:
		t.Fatalf("B completed with A answer: %s", authResultText(t, r))
	case <-aDrained:
	case <-time.After(3 * time.Second):
		t.Fatal("late A response was not drained")
	}
	if len(ids) != 2 {
		t.Fatalf("fixture did not observe two invocations: %v", ids)
	}
	if _, err = control.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	result := awaitAuthResult(t, bResult)
	text := authResultText(t, result)
	if result.IsError || !strings.Contains(text, "b@example.test") || strings.Contains(text, "a@example.test") {
		t.Fatalf("B received another invocation's session: %s", text)
	}
}
