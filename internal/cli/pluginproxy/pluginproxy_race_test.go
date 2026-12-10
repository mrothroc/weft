package pluginproxy

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

func TestProxyRegistry_ConcurrentRegisterReset(t *testing.T) {
	const parentCount = 12
	parents := make([]*cobra.Command, 0, parentCount)
	tools := make([]app.ActiveBundleTool, 0, parentCount)
	names := make([]string, 0, parentCount)
	for i := 0; i < parentCount; i++ {
		name := fmt.Sprintf("race-distinct-%d", i)
		parents = append(parents, &cobra.Command{Use: "weft"})
		tools = append(tools, raceTool(name))
		names = append(names, name)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var readerWG sync.WaitGroup
	for i := 0; i < 8; i++ {
		readerWG.Add(1)
		go func(offset int) {
			defer readerWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				default:
					name := names[offset%len(names)]
					_ = lookupTool(name)
					_ = lookupActionTool(name, "status")
					offset++
				}
			}
		}(i)
	}

	errCh := make(chan error, parentCount)
	var writerWG sync.WaitGroup
	for i := range parents {
		i := i
		writerWG.Add(1)
		go func() {
			defer writerWG.Done()
			for j := 0; j < 40; j++ {
				if err := Register(parents[i], []app.ActiveBundleTool{tools[i]}); err != nil {
					errCh <- err
					return
				}
				if j%2 == 0 {
					Reset(parents[i])
				}
			}
			Reset(parents[i])
		}()
	}

	done := make(chan struct{})
	go func() {
		writerWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cancel()
		readerWG.Wait()
		t.Fatal("concurrent Register/Reset timed out")
	}
	cancel()
	readerWG.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("Register: %v", err)
		}
	}

	for _, parent := range parents {
		Reset(parent)
	}
	requireRaceStateCleared(t, parents, names)
}

func TestProxyRegistry_ConcurrentRegisterResetSameParent(t *testing.T) {
	parent := &cobra.Command{Use: "weft"}
	name := "race-shared-parent"
	tool := raceTool(name)

	ctx, cancel := context.WithCancel(context.Background())
	var readerWG sync.WaitGroup
	for i := 0; i < 6; i++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				default:
					_ = lookupTool(name)
					_ = lookupActionTool(name, "echo")
				}
			}
		}()
	}

	errCh := make(chan error, 16)
	var writerWG sync.WaitGroup
	for i := 0; i < 16; i++ {
		writerWG.Add(1)
		go func(offset int) {
			defer writerWG.Done()
			for j := 0; j < 35; j++ {
				if err := Register(parent, []app.ActiveBundleTool{tool}); err != nil {
					errCh <- err
					return
				}
				if (j+offset)%3 == 0 {
					Reset(parent)
				}
			}
		}(i)
	}

	done := make(chan struct{})
	go func() {
		writerWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cancel()
		readerWG.Wait()
		t.Fatal("same-parent Register/Reset timed out")
	}
	cancel()
	readerWG.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("Register: %v", err)
		}
	}

	Reset(parent)
	requireRaceStateCleared(t, []*cobra.Command{parent}, []string{name})
	if got := childWithName(parent, name); got != nil {
		t.Fatalf("parent still has %q command after Reset", name)
	}
}

func raceTool(name string) app.ActiveBundleTool {
	bt := testTool(actionSchemaWithActions("status", "echo"), &fakeTransport{})
	bt.Name = name
	bt.OwnerPlugin = "race-owner-" + name
	bt.SourceRank = 1
	return bt
}

func requireRaceStateCleared(t *testing.T, parents []*cobra.Command, names []string) {
	t.Helper()
	defaultRegistry.mu.Lock()
	defer defaultRegistry.mu.Unlock()
	for _, parent := range parents {
		if _, ok := defaultRegistry.dynamicByParent[parent]; ok {
			t.Fatalf("dynamic parent %p still registered", parent)
		}
	}
	for _, name := range names {
		if _, ok := defaultRegistry.toolByName[name]; ok {
			t.Fatalf("tool route %q still registered", name)
		}
		if _, ok := defaultRegistry.toolByAction[name]; ok {
			t.Fatalf("action routes for %q still registered", name)
		}
	}
}
