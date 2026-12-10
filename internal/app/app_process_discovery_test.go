package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

// BenchmarkBootProcessDiscovery measures just provider discovery within real
// App boots, after warming the bundled cache. It excludes subprocess startup.
func BenchmarkBootProcessDiscovery(b *testing.B) {
	b.Setenv("HOME", b.TempDir())
	b.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", b.TempDir())
	root := b.TempDir()
	if _, err := plugin.DiscoverBundledProcessProviderExcluding(root, nil); err != nil {
		b.Fatal(err)
	}
	old := appDiscoverProcessProvider
	defer func() { appDiscoverProcessProvider = old }()
	var elapsed time.Duration
	calls := 0
	appDiscoverProcessProvider = func(root string, disabled map[string]struct{}) (process.ProcessProvider, error) {
		start := time.Now()
		provider, err := plugin.DiscoverBundledProcessProviderExcluding(root, disabled)
		elapsed += time.Since(start)
		calls++
		return provider, err
	}
	cfg := &config.ResolvedConfig{Config: &config.Config{}, Scope: config.ScopeUser}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a, err := New(filepath.Join(root, "boot.db"), root, cfg, nil, "", "", capability.New())
		if err != nil {
			b.Fatal(err)
		}
		if err := a.Close(); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(elapsed.Nanoseconds())/float64(b.N), "discovery-ns/boot")
	b.ReportMetric(float64(calls)/float64(b.N), "discoveries/boot")
}

func discoverAppTestProvider(t *testing.T, root string) process.ProcessProvider {
	t.Helper()
	provider, err := plugin.DiscoverBundledProcessProviderExcluding(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

// A counted provider proves the daemon consumes the very provider observed at
// the services loader, rather than independently discovering an equivalent map.
type countedBootProvider struct {
	process.ProcessProvider
	lists int
	gets  int
}

func (p *countedBootProvider) ListPatterns(ctx context.Context) ([]string, error) {
	p.lists++
	return p.ProcessProvider.ListPatterns(ctx)
}

func (p *countedBootProvider) GetPattern(ctx context.Context, name string) ([]byte, error) {
	p.gets++
	return p.ProcessProvider.GetPattern(ctx, name)
}

func TestBootProcessDiscoveryShared(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			isolateAppProcessDiscovery(t)
			root := t.TempDir()
			// Include duplicates and empty names to exercise the same normalization
			// both old call sites obtained from cfg.PluginsDisabled.
			cfg := &config.ResolvedConfig{Config: &config.Config{
				Process:         "software-engineering",
				PluginsDisabled: []string{"disabled-provider", "", "disabled-provider", "another-provider"},
			}, Scope: config.ScopeUser}
			wantDisabled := map[string]struct{}{"disabled-provider": {}, "another-provider": {}}
			oldDiscover, oldLoad := appDiscoverProcessProvider, process.LoadWithProvider
			oldLogger := slog.Default()
			var logs bytes.Buffer
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() {
				appDiscoverProcessProvider, process.LoadWithProvider = oldDiscover, oldLoad
				slog.SetDefault(oldLogger)
			})
			calls, loads := 0, 0
			serviceLists, serviceGets := 0, 0
			var shared *countedBootProvider
			discoveryErr := errors.New("injected process discovery failure")
			appDiscoverProcessProvider = func(gotRoot string, disabled map[string]struct{}) (process.ProcessProvider, error) {
				calls++
				if gotRoot != root {
					t.Errorf("discovery root = %q, want %q", gotRoot, root)
				}
				if !reflect.DeepEqual(disabled, wantDisabled) {
					t.Errorf("discovery disabled = %v, want legacy consumers' set %v", disabled, wantDisabled)
				}
				if fail {
					return nil, discoveryErr
				}
				provider, err := plugin.DiscoverBundledProcessProviderExcluding(gotRoot, disabled)
				if err != nil {
					return nil, err
				}
				shared = &countedBootProvider{ProcessProvider: provider}
				return shared, nil
			}
			process.LoadWithProvider = func(ctx context.Context, gotRoot, name string, provider process.ProcessProvider) (*process.ProcessDefinition, error) {
				loads++
				if gotRoot != root || name != cfg.Process {
					t.Errorf("services loader arguments = (%q, %q)", gotRoot, name)
				}
				if fail {
					if provider != nil {
						t.Errorf("services provider = %v, want nil", provider)
					}
				} else if provider != shared || provider == nil {
					t.Errorf("services did not receive the discovered provider")
				}
				def, err := oldLoad(ctx, gotRoot, name, provider)
				if shared != nil {
					serviceLists, serviceGets = shared.lists, shared.gets
				}
				return def, err
			}
			a, err := New(filepath.Join(root, "boot.db"), root, cfg, nil, "", "", capability.New())
			if err != nil {
				t.Fatalf("boot must degrade, not fail: %v", err)
			}
			defer func() {
				if err := a.Close(); err != nil {
					t.Error(err)
				}
			}()
			if calls != 1 {
				t.Errorf("provider discoveries per boot = %d, want 1", calls)
			}
			if loads != 1 {
				t.Errorf("services loads = %d, want 1", loads)
			}
			resolver := reflect.ValueOf(a.daemonTool).Elem().FieldByName("dispatch").FieldByName("processResolver")
			if fail {
				for _, consumer := range []string{"services", "daemon"} {
					message := "failed to discover bundled process provider for " + consumer
					if strings.Count(logs.String(), message) != 1 {
						t.Errorf("want exactly one %s warning; logs: %s", consumer, logs.String())
					}
				}
				if a.hasCodeReviewGate {
					t.Error("services unexpectedly loaded the unavailable plugin workflow")
				}
				// A nil provider does NOT imply a nil resolver: NewProcessResolver
				// retains the embedded default workflow. Preserve this pre-hoist behavior.
				if resolver.IsNil() {
					t.Error("daemon lost its embedded fallback resolver")
				} else {
					cache := resolver.Elem().FieldByName("cache")
					if cache.Len() != 1 || !cache.MapIndex(reflect.ValueOf("default")).IsValid() {
						t.Error("degraded daemon must retain only the embedded default workflow")
					}
				}
			} else {
				if !a.hasCodeReviewGate {
					t.Error("services did not construct the configured workflow")
				}
				if resolver.IsNil() {
					t.Error("daemon resolver missing")
				}
				if shared.lists <= serviceLists || shared.gets <= serviceGets {
					t.Errorf("shared provider not consumed by both loaders: lists=%d gets=%d", shared.lists, shared.gets)
				}
			}
		})
	}
}
