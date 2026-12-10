package cli

import (
	"bytes"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

func TestReconcileDaemonPluginOwnersPolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		broken bool
		empty  bool
	}{
		{name: "success"},
		{name: "warning", broken: true},
		{name: "fatal", empty: true},
		{name: "joined_fatal", broken: true, empty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := plugin.NewPluginManager()
			t.Cleanup(func() { _ = pm.Close() })
			var discovered []plugin.DiscoveredPlugin
			if tc.empty {
				discovered = append(discovered, plugin.DiscoveredPlugin{Source: plugin.SourceUser, Manifest: &plugin.Manifest{
					Name: "empty-review-owner", Version: "1.0.0", Transport: "http", Endpoint: "http://127.0.0.1:1",
					Components: plugin.NewComponentMap(map[string]*plugin.Component{"review": {Enabled: true}}),
				}})
			}
			if tc.broken {
				binary, err := exec.LookPath("true")
				if err != nil {
					t.Fatal(err)
				}
				discovered = append(discovered, plugin.DiscoveredPlugin{Source: plugin.SourceUser, Manifest: &plugin.Manifest{
					Name: "broken-owner", Version: "1.0.0", Transport: "stdio", Binary: binary,
					Components: plugin.NewComponentMap(map[string]*plugin.Component{"telemetry": {Enabled: true}}),
				}})
			}
			if err := pm.Load(discovered); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			oldLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(oldLogger) })
			warning, fatal := reconcileDaemonPluginOwners(pm, coreplugin.NewConfigSnapshot(nil, nil), "policy-test")
			if (fatal != nil) != tc.empty || (warning != nil) != (tc.broken && !tc.empty) {
				t.Fatalf("warning=%v fatal=%v, broken=%v empty=%v", warning, fatal, tc.broken, tc.empty)
			}
			if warning != nil && fatal != nil {
				t.Fatal("warning and fatal must be mutually exclusive")
			}
			var diagnostic *plugin.ReviewOwnerDeclaresNoGateTypesError
			if tc.empty && (!errors.As(fatal, &diagnostic) || diagnostic.Plugin != "empty-review-owner") {
				t.Fatalf("fatal must preserve the typed review diagnostic: %v", fatal)
			}
			const activationCause = "activating [telemetry] on broken-owner"
			if tc.broken && !strings.Contains(errors.Join(warning, fatal).Error(), activationCause) {
				t.Fatalf("activation cause was lost: warning=%v fatal=%v", warning, fatal)
			}
			if tc.empty && tc.broken {
				joined, ok := fatal.(interface{ Unwrap() []error })
				if !ok || len(joined.Unwrap()) < 2 {
					t.Fatalf("fatal must retain the complete joined error: %v", fatal)
				}
			}
			logCount := strings.Count(logs.String(), "msg=\"plugin ownership reconcile failed\" surface=policy-test")
			wantLogs := 0
			if warning != nil {
				wantLogs = 1
				if !strings.Contains(logs.String(), activationCause) {
					t.Fatalf("warning log lost its cause: %s", logs.String())
				}
			}
			if logCount != wantLogs {
				t.Fatalf("helper warning count=%d, want %d: %s", logCount, wantLogs, logs.String())
			}
		})
	}
}
