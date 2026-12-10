package procidentity

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// stallingMachine answers from script in call order; a "" entry, or any call
// past the end of script, stalls until the capture's budget ends.
type stallingMachine struct {
	mu     sync.Mutex
	script []string
	calls  int
}

func (m *stallingMachine) read(ctx context.Context) (string, error) {
	m.mu.Lock()
	call := m.calls
	m.calls++
	m.mu.Unlock()
	if call < len(m.script) && m.script[call] != "" {
		return m.script[call], nil
	}
	<-ctx.Done()
	return "", ctx.Err()
}

func (m *stallingMachine) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func cachedHostSources(cache *machineIdentityCache, machine *stallingMachine) processHostSources {
	return processHostSources{machine: cache.source(machine.read), boot: hostSource("boot"), view: hostSource("view")}
}

// The machine identity is invariant for a process's lifetime, so a capture
// after the first one must not wait on the machine source again. Under heavy
// load the darwin source (an ioreg exec) can outlast the fixed capture budget.
func TestProcessHostIdentityCachesMachineSourceAcrossCaptures(t *testing.T) {
	cache := &machineIdentityCache{}
	machine := &stallingMachine{script: []string{"machine"}}
	first, err := captureProcessHostIdentity(t.Context(), cachedHostSources(cache, machine))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		started := time.Now()
		again, err := captureProcessHostIdentity(t.Context(), cachedHostSources(cache, machine))
		if err != nil || again != first {
			t.Fatalf("capture after the first re-read a stalled machine source: id=%+v err=%v after %s", again, err, time.Since(started))
		}
	}
	if calls := machine.count(); calls != 1 {
		t.Fatalf("machine source read %d times across three captures, want 1", calls)
	}
}

// A first capture whose machine source stalls fails closed with the existing
// refusal, and the failure is not remembered: the next capture reads again.
func TestProcessHostIdentityFirstMachineStallFailsClosed(t *testing.T) {
	cache := &machineIdentityCache{}
	machine := &stallingMachine{script: []string{"", "machine"}}
	id, err := captureProcessHostIdentity(t.Context(), cachedHostSources(cache, machine))
	if err == nil || id != (public.ProcessHostIdentity{}) || !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), processHostSourceUnavailable) {
		t.Fatalf("stalled first capture = %+v, %v; want the typed source-unavailable refusal and no identity", id, err)
	}
	recovered, err := captureProcessHostIdentity(t.Context(), cachedHostSources(cache, machine))
	if err != nil || recovered.ScopeID == "" {
		t.Fatalf("capture after a failed first read = %+v, %v", recovered, err)
	}
	if _, err := captureProcessHostIdentity(t.Context(), cachedHostSources(cache, machine)); err != nil {
		t.Fatal(err)
	}
	if calls := machine.count(); calls != 2 {
		t.Fatalf("machine source read %d times, want 2: one failed read, one successful read, then the cache", calls)
	}
}

// Only an accepted value is remembered: a blank answer stays a refusal and is
// read again next time.
func TestProcessHostIdentityDoesNotCacheBlankMachine(t *testing.T) {
	cache := &machineIdentityCache{}
	machine := &stallingMachine{script: []string{" ", "machine"}}
	if _, err := captureProcessHostIdentity(t.Context(), cachedHostSources(cache, machine)); err == nil {
		t.Fatal("blank machine identity was accepted")
	}
	if _, err := captureProcessHostIdentity(t.Context(), cachedHostSources(cache, machine)); err != nil {
		t.Fatal(err)
	}
}
