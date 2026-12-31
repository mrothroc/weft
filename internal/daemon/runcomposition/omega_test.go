package runcomposition

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// cannedDaemonRouter returns a fixed result for every RouteDaemon call and
// counts the calls so cache behavior can be asserted.
type cannedDaemonRouter struct {
	result json.RawMessage
	calls  int
}

func (r *cannedDaemonRouter) RouteDaemon(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	r.calls++
	return &plugin.Response{Type: plugin.TypeResponse, Result: r.result}, nil
}

// TestOmegaQuerier_ReturnsEngineOmega verifies the host decodes the plugin's
// raw remote-provider omega JSON and returns the per-engine omega/stable pair.
func TestOmegaQuerier_ReturnsEngineOmega(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{
		"claude": {"omega": 0.7, "stable": true, "sample_size": 80},
		"codex":  {"omega": 0.2, "stable": false, "sample_size": 10}
	}`)}
	q := &pluginOmegaQuerier{router: router, ttl: defaultOmegaCacheTTL}

	omega, stable := q.GetEngineOmegaAtGate(context.Background(), "claude", "code_review")
	if omega != 0.7 || !stable {
		t.Errorf("claude omega = (%v, %v), want (0.7, true)", omega, stable)
	}
	omega, stable = q.GetEngineOmegaAtGate(context.Background(), "codex", "design_review")
	if omega != 0.2 || stable {
		t.Errorf("codex omega = (%v, %v), want (0.2, false)", omega, stable)
	}
}

// TestOmegaQuerier_UnknownEngine returns (0,false) so the WEAK_ENGINE path does
// not escalate an engine it has no data for.
func TestOmegaQuerier_UnknownEngine(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{"claude": {"omega": 0.9, "stable": true}}`)}
	q := &pluginOmegaQuerier{router: router, ttl: defaultOmegaCacheTTL}

	if omega, stable := q.GetEngineOmegaAtGate(context.Background(), "unknown", "g"); omega != 0 || stable {
		t.Errorf("unknown engine = (%v, %v), want (0, false)", omega, stable)
	}
}

// TestOmegaQuerier_EngineModelKey resolves engine:model keys when no exact
// engine key exists, taking the highest (weakest) omega across models.
func TestOmegaQuerier_EngineModelKey(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{
		"claude:sonnet": {"omega": 0.4, "stable": true},
		"claude:haiku":  {"omega": 0.8, "stable": true}
	}`)}
	q := &pluginOmegaQuerier{router: router, ttl: defaultOmegaCacheTTL}

	omega, stable := q.GetEngineOmegaAtGate(context.Background(), "claude", "g")
	if omega != 0.8 || !stable {
		t.Errorf("engine:model resolve = (%v, %v), want (0.8, true)", omega, stable)
	}
}

// TestOmegaQuerier_CachesWithinTTL verifies a single daemon round-trip serves
// many lookups within the TTL window (no per-gate HTTP cost).
func TestOmegaQuerier_CachesWithinTTL(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{"claude": {"omega": 0.5, "stable": true}}`)}
	q := &pluginOmegaQuerier{router: router, ttl: time.Hour}

	for i := 0; i < 5; i++ {
		q.GetEngineOmegaAtGate(context.Background(), "claude", "g")
	}
	if router.calls != 1 {
		t.Errorf("router calls = %d, want 1 (cached within TTL)", router.calls)
	}
}

// TestOmegaQuerier_RefetchesAfterTTL verifies the cache expires and re-fetches
// once the TTL elapses.
func TestOmegaQuerier_RefetchesAfterTTL(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{"claude": {"omega": 0.5, "stable": true}}`)}
	q := &pluginOmegaQuerier{router: router, ttl: time.Nanosecond}

	q.GetEngineOmegaAtGate(context.Background(), "claude", "g")
	time.Sleep(time.Millisecond)
	q.GetEngineOmegaAtGate(context.Background(), "claude", "g")
	if router.calls < 2 {
		t.Errorf("router calls = %d, want >= 2 (refetch after TTL)", router.calls)
	}
}

// TestOmegaQuerier_DegradesOnRouterError returns (0,false) on a routing failure
// rather than escalating on missing data.
func TestOmegaQuerier_DegradesOnRouterError(t *testing.T) {
	q := &pluginOmegaQuerier{router: errorDaemonRouter{}}
	if omega, stable := q.GetEngineOmegaAtGate(context.Background(), "claude", "g"); omega != 0 || stable {
		t.Errorf("degraded omega = (%v, %v), want (0, false)", omega, stable)
	}
}

// TestOmegaQuerier_ServesLastGoodCacheOnError verifies a transient error after
// a successful fetch serves the prior cached map rather than flapping to zero.
func TestOmegaQuerier_ServesLastGoodCacheOnError(t *testing.T) {
	router := &flakyDaemonRouter{result: json.RawMessage(`{"claude": {"omega": 0.6, "stable": true}}`)}
	q := &pluginOmegaQuerier{router: router, ttl: time.Nanosecond}

	if omega, _ := q.GetEngineOmegaAtGate(context.Background(), "claude", "g"); omega != 0.6 {
		t.Fatalf("first omega = %v, want 0.6", omega)
	}
	router.fail = true
	time.Sleep(time.Millisecond)
	if omega, stable := q.GetEngineOmegaAtGate(context.Background(), "claude", "g"); omega != 0.6 || !stable {
		t.Errorf("after-error omega = (%v, %v), want last-good (0.6, true)", omega, stable)
	}
}

// flakyDaemonRouter succeeds until fail is set, then errors.
type flakyDaemonRouter struct {
	result json.RawMessage
	fail   bool
}

func (r *flakyDaemonRouter) RouteDaemon(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	if r.fail {
		return nil, context.DeadlineExceeded
	}
	return &plugin.Response{Type: plugin.TypeResponse, Result: r.result}, nil
}

// gatedDaemonRouter blocks every RouteDaemon call until release is closed,
// simulating a plugin whose metrics RPC hangs. It records when the first
// (blocking) call started so the test can prove a concurrent reader returned
// before the fetch unblocked.
type gatedDaemonRouter struct {
	result   json.RawMessage
	release  chan struct{}
	started  chan struct{}
	once     sync.Once
	callsHit int64
}

func (r *gatedDaemonRouter) RouteDaemon(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	atomic.AddInt64(&r.callsHit, 1)
	r.once.Do(func() { close(r.started) })
	<-r.release // block until the test releases the hung fetch
	return &plugin.Response{Type: plugin.TypeResponse, Result: r.result}, nil
}

func (r *gatedDaemonRouter) calls() int { return int(atomic.LoadInt64(&r.callsHit)) }

// TestOmegaQuerier_HangingFetchDoesNotBlockReaders is the core concurrency
// guarantee: while one goroutine's refresh RPC is hung inside q.fetch, other
// goroutines reading the cache must not block on the held mutex. With a primed
// cache, a concurrent reader served the last-good map and returns immediately
// even though the in-flight refresh never completes.
func TestOmegaQuerier_HangingFetchDoesNotBlockReaders(t *testing.T) {
	router := &gatedDaemonRouter{
		result:  json.RawMessage(`{"claude": {"omega": 0.5, "stable": true}}`),
		release: make(chan struct{}),
		started: make(chan struct{}),
	}
	// Prime the cache with a successful fetch, then expire it so the next read
	// triggers (and hangs on) a refresh.
	q := &pluginOmegaQuerier{router: router, ttl: time.Nanosecond}
	close(router.release)
	if omega, _ := q.GetEngineOmegaAtGate(context.Background(), "claude", "g"); omega != 0.5 {
		t.Fatalf("priming omega = %v, want 0.5", omega)
	}

	// Re-arm the gate so the next refresh hangs.
	router.release = make(chan struct{})
	router.started = make(chan struct{})
	router.once = sync.Once{}
	time.Sleep(time.Millisecond) // ensure the TTL has elapsed

	// Goroutine A triggers the refresh and hangs inside q.fetch.
	hung := make(chan struct{})
	go func() {
		q.GetEngineOmegaAtGate(context.Background(), "claude", "g")
		close(hung)
	}()
	<-router.started // refresh is now in flight, holding no lock

	// Goroutine B must read the cache and return promptly despite the hang.
	read := make(chan float64, 1)
	go func() {
		omega, _ := q.GetEngineOmegaAtGate(context.Background(), "claude", "g")
		read <- omega
	}()

	select {
	case omega := <-read:
		if omega != 0.5 {
			t.Errorf("concurrent read during hung refresh = %v, want last-good 0.5", omega)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent read blocked on the hung refresh (mutex held across RPC)")
	}

	// Release the hung fetch so the goroutine can exit cleanly.
	close(router.release)
	<-hung
}

// TestOmegaQuerier_CoalescesConcurrentRefresh verifies a stale cache under
// concurrent load triggers only a single in-flight refresh (singleflight):
// readers that arrive while a refresh is running serve the existing cache
// instead of each launching their own RPC.
func TestOmegaQuerier_CoalescesConcurrentRefresh(t *testing.T) {
	router := &gatedDaemonRouter{
		result:  json.RawMessage(`{"claude": {"omega": 0.5, "stable": true}}`),
		release: make(chan struct{}),
		started: make(chan struct{}),
	}
	q := &pluginOmegaQuerier{router: router, ttl: time.Nanosecond}
	close(router.release)
	q.GetEngineOmegaAtGate(context.Background(), "claude", "g") // prime
	calls := router.calls()

	router.release = make(chan struct{})
	router.started = make(chan struct{})
	router.once = sync.Once{}
	time.Sleep(time.Millisecond)

	go func() { q.GetEngineOmegaAtGate(context.Background(), "claude", "g") }()
	<-router.started // one refresh in flight

	// Many concurrent readers arrive during the in-flight refresh; none should
	// launch a second RPC.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.GetEngineOmegaAtGate(context.Background(), "claude", "g")
		}()
	}
	wg.Wait()

	if got := router.calls(); got != calls+1 {
		t.Errorf("router calls during concurrent refresh = %d, want %d (single coalesced refresh)", got, calls+1)
	}
	close(router.release)
}

func TestWorkerOmega_RestartLatchDropsStaleMap(t *testing.T) {
	for name, failure := range map[string]error{
		"restart-required": fmt.Errorf("routed metrics: %w", &plugin.DaemonBindingsChangedError{
			Surface: "worker omega", OldOwner: "owner-before", NewOwner: "owner-after", Reason: "component owner changed",
		}),
		"transient": errors.New("temporary provider failure"),
	} {
		t.Run(name, func(t *testing.T) {
			pm := plugin.NewPluginManager()
			t.Cleanup(func() { _ = pm.Close() })
			transport := plugin.NewEmbeddedTransport()
			if err := transport.RegisterHandler("daemon", daemonproto.MethodMetrics, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"engine-before":{"omega":0.6,"stable":true}}`), nil
			}); err != nil {
				t.Fatal(err)
			}
			pm.LoadEmbeddedWithTransport(&plugin.Manifest{Name: "owner-before", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}})}, transport)
			var routedError error
			router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), pm.ComponentBindings("daemon"), func(string) error { return routedError })
			q := &pluginOmegaQuerier{router: router, ttl: time.Hour}
			before := q.omegaMap(context.Background())
			if entry, ok := before["engine-before"]; !ok || entry.Omega != 0.6 || !entry.Stable {
				t.Fatalf("initial metrics = %v, want engine-before", before)
			}
			routedError = failure
			if _, err := q.fetch(context.Background()); !errors.Is(err, failure) {
				t.Fatalf("fixture routed error = %v, want original failure", err)
			}
			q.fetched = time.Time{}
			for read := 0; read < 2; read++ {
				got := q.omegaMap(context.Background())
				if name == "restart-required" {
					if got != nil {
						t.Fatalf("read %d: restart latch must drop stale omega map; got %v", read, got)
					}
				} else if !reflect.DeepEqual(got, before) {
					t.Fatalf("transient read %d = %v, want last good map %v", read, got, before)
				}
			}
			if name == "restart-required" {
				if q.hasCache || q.cache != nil {
					t.Fatal("restart latch must erase cached omega metrics")
				}
				routedError = nil
				if got := q.omegaMap(context.Background()); got != nil {
					t.Fatalf("restart latch must persist even if provider recovers; got %v", got)
				}
				if omega, stable := q.GetEngineOmegaAtGate(context.Background(), "engine-before", "gate"); omega != 0 || stable {
					t.Fatalf("latched public omega lookup = (%v, %t), want no signal", omega, stable)
				}
			} else if !q.hasCache || !reflect.DeepEqual(q.cache, before) {
				t.Fatal("transient failure must retain the old cache")
			}
		})
	}
}

type scopedOmegaRouter struct {
	scope  string
	result string
	reads  int
	err    error
}

func (r *scopedOmegaRouter) RouteDaemon(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	if req.Method == "task_get" {
		return &plugin.Response{Result: json.RawMessage(fmt.Sprintf(`{"found":true,"task":{"id":"task","container_id":%q}}`, r.scope))}, nil
	}
	r.reads++
	return &plugin.Response{Result: json.RawMessage(r.result)}, r.err
}

func TestScopedOmega_ExactOrNoSignal(t *testing.T) {
	r := &scopedOmegaRouter{scope: "A", result: `{"e":{"project_id":"A","model":"m:1","gate_name":"g","omega":1,"stable":true,"sample_size":5,"pairs":10}}`}
	q := &pluginOmegaQuerier{router: r, scoped: true}
	in := worker.OmegaQuery{TaskID: "task", Engine: "e", Model: "m:1", GateName: "g"}
	check := func(score float64, stable bool, reads int) {
		t.Helper()
		got, ok := q.GetOmega(t.Context(), in)
		if got != score || ok != stable || r.reads != reads {
			t.Fatalf("omega=%v stable=%t metrics calls=%d", got, ok, r.reads)
		}
	}
	check(1, true, 1)
	r.scope = "B"
	check(0, false, 2)
	r.scope = ""
	check(0, false, 2)
	r.scope = "A"
	in.Model = "m:2"
	check(0, false, 3)
	in.Model = "m:1"
	in.GateName = "other"
	check(0, false, 4)
	in.GateName = "g"
	r.result = `{"e":{"omega":1,"stable":true}}`
	check(0, false, 5)
	r.err = fmt.Errorf("metrics: %w", &plugin.DaemonBindingsChangedError{Surface: "worker omega"})
	check(0, false, 6)
	r.err = nil
	check(0, false, 6)
}
