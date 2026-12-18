package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/plugincheck"
	"wefthq.dev/weft/internal/plugin"
)

func TestPluginCheckEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		states []string
		want   string
		code   int
	}{
		{nil, "NOT_APPLICABLE", 3}, {[]string{"MATCH"}, "MATCH", 0}, {[]string{"MATCH", "DIVERGED"}, "DIVERGED", 1}, {[]string{"DIVERGED", "UNVERIFIABLE", "MATCH"}, "UNVERIFIABLE", 2}, {[]string{"UNVERIFIABLE", "DIVERGED"}, "UNVERIFIABLE", 2}, {[]string{"NOT_APPLICABLE", "MATCH"}, "MATCH", 0},
	} {
		r := pluginCheckReport{}
		for _, s := range tc.states {
			r.Plugins = append(r.Plugins, pluginCheckEntry{Assessment: plugincheck.Assessment{Outcome: s}})
		}
		finishPluginCheck(&r)
		var out bytes.Buffer
		err := printPluginCheck(&out, r, "json")
		var actual pluginCheckReport
		if e := json.Unmarshal(out.Bytes(), &actual); e != nil {
			t.Fatal(e)
		}
		rc := 0
		if err != nil {
			rc = commandExitCode(err)
		}
		if rc != tc.code || actual.ExitCode != tc.code || actual.Outcome != tc.want {
			t.Fatalf("envelope=%s rc=%d want=%s/%d", out.String(), rc, tc.want, tc.code)
		}
	}
}
func TestPluginCheckFlags(t *testing.T) {
	for _, name := range []string{"force", "project"} {
		if pluginInstallCmd().Flags().Lookup(name) == nil {
			t.Fatalf("remedy flag --%s absent", name)
		}
	}
	for _, args := range [][]string{{"--output", "yaml"}, {"--imaginary"}, {"one", "two"}} {
		cmd := pluginCheckCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		err := cmd.Execute()
		if err == nil || commandExitCode(err) != 2 {
			t.Fatalf("invalid invocation %v: %v", args, err)
		}
	}
}
func checkFixturePlugin(t *testing.T, dir string) plugin.DiscoveredPlugin {
	t.Helper()
	m, err := plugin.ParseManifest([]byte("name: probe\nversion: 1.0.0\ntransport: stdio\nbinary: ./probe\ncomponents:\n  tools:\n    enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	return plugin.DiscoveredPlugin{Manifest: m, Dir: dir, Source: plugin.SourceUser}
}
func TestPluginCheckArtifactScope(t *testing.T) {
	dir := t.TempDir()
	h := &debug.BuildInfo{Main: debug.Module{Path: "example.test/host", Version: "v1.0.0"}}
	for _, tc := range []struct {
		name, source, transport, want, reason string
		disabled                              bool
	}{
		{"bundled", plugin.SourceBundled, "stdio", "NOT_APPLICABLE", "bundled_distribution", false},
		{"embedded", plugin.SourceEmbedded, "stdio", "NOT_APPLICABLE", "embedded_distribution", false},
		{"disabled", plugin.SourceUser, "stdio", "NOT_APPLICABLE", "disabled_plugin", true},
		{"remote", plugin.SourceUser, "http", "UNVERIFIABLE", "remote_transport", false},
		{"missing", plugin.SourceUser, "stdio", "UNVERIFIABLE", "binary_resolution_failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dp := checkFixturePlugin(t, dir)
			dp.Source = tc.source
			dp.Manifest.Transport = tc.transport
			e := assessPluginBuild(h, dp, tc.disabled)
			if e.Outcome != tc.want || !strings.HasPrefix(e.Reason, tc.reason) {
				t.Fatalf("artifact scope: %+v", e)
			}
		})
	}
	dp := checkFixturePlugin(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "probe"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if e := assessPluginBuild(h, dp, false); e.Outcome != "UNVERIFIABLE" || !strings.HasPrefix(e.Reason, "plugin_build_info_missing") {
		t.Fatalf("script must not pass: %+v", e)
	}
	dp.Manifest.Components = plugin.ComponentMap{}
	if e := assessPluginBuild(h, dp, false); e.Reason != "asset_only" {
		t.Fatalf("asset scope: %+v", e)
	}
}
func TestPluginCheckDiscovery(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(t.TempDir(), "cache"))
	r := inspectPluginBuilds(root, "not-installed")
	if r.Outcome != PluginOutcomeAbsent || r.ExitCode != 3 {
		t.Fatalf("absence: %+v", r)
	}
	r = inspectPluginBuilds(root, "")
	if r.Outcome != "NOT_APPLICABLE" || r.ExitCode != 3 {
		t.Fatalf("bundled-only: %+v", r)
	}
	for _, base := range []string{home, root} {
		dir := filepath.Join(base, ".weft", "plugins", "probe")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("name: probe\nversion: 1.0.0\ntransport: stdio\nbinary: ./probe\ncomponents:\n  tools:\n    enabled: true\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	r = inspectPluginBuilds(root, "probe")
	if r.ExitCode != 2 || len(r.Plugins) != 1 || r.Plugins[0].Source != plugin.SourceProject {
		t.Fatalf("project precedence/missing binary: %+v", r)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "plugins", "probe", "plugin.yaml"), []byte("invalid: ["), 0644); err != nil {
		t.Fatal(err)
	}
	r = inspectPluginBuilds(root, "")
	if r.ExitCode != 2 || !strings.HasPrefix(r.Reason, "discovery_failed") {
		t.Fatalf("strict discovery: %+v", r)
	}
}

type ownedCheckFailure struct{ cause error }

func (ownedCheckFailure) Error() string       { return "unauthorized" }
func (ownedCheckFailure) PluginOwner() string { return "probe" }
func (ownedCheckFailure) ExitCode() int       { return 7 }
func (e ownedCheckFailure) Unwrap() error     { return e.cause }

func TestPluginFailureDiagnostics(t *testing.T) {
	t.Setenv(plugincheck.DisableDiagnostics, "")
	const skipped = "plugin build-version check: skipped (failure is not a plugin protocol or startup error); run weft plugin check probe to verify builds\n"
	for _, tc := range []struct {
		name      string
		err       error
		startup   bool
		wantCalls int
		wantLine  string
	}{
		{"success", nil, false, 0, ""},
		{"unrelated", errors.New("unauthorized"), false, 0, ""},
		{"domain_refusal", ownedCheckFailure{&transport.ProtocolError{Code: "REVIEW_ROOT_REMOTE_UNREACHABLE", Message: "origin unreachable"}}, false, 0, skipped},
		{"message_only", ownedCheckFailure{errors.New("UNKNOWN_METHOD: unknown action")}, false, 0, skipped},
		{"unknown_method", ownedCheckFailure{&transport.ProtocolError{Code: "UNKNOWN_METHOD"}}, false, 1, ""},
		{"method_absent_kind", ownedCheckFailure{daemonproto.ErrorWithKind(transport.ProtocolCodeNotFound, "absent", daemonproto.ErrorKindMethodNotFound)}, false, 1, ""},
		{"entity_absent", ownedCheckFailure{&transport.ProtocolError{Code: transport.ProtocolCodeNotFound}}, false, 0, skipped},
		{"typed_nil_protocol", ownedCheckFailure{(*transport.ProtocolError)(nil)}, false, 0, skipped},
		{"invalid_message", ownedCheckFailure{&transport.ProtocolError{Code: transport.ProtocolCodeInvalidMessage}}, false, 1, ""},
		{"frame_size", ownedCheckFailure{&transport.FrameSizeError{}}, false, 1, ""},
		{"version_negotiation", ownedCheckFailure{fmt.Errorf("handshake: %w", plugin.ErrVersionMismatch)}, false, 1, ""},
		{"typed_boot", fmt.Errorf("boot: %w", &app.PluginStartupError{Failures: []app.PluginStartupFailure{{Plugin: "probe", Err: errors.New("offline")}}}), false, 1, ""},
		{"unknown_boot", errors.New("boot"), true, 1, ""},
		{"pre_run_boot", &cliAppStartupError{cause: errors.New("boot")}, false, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			calls := 0
			emitPluginFailureDiagnosticsWith(&out, tc.err, tc.startup, func(name string) pluginCheckReport {
				calls++
				return pluginCheckReport{Outcome: PluginOutcomeAbsent, ExitCode: 3}
			})
			if calls != tc.wantCalls {
				t.Fatalf("build inspections = %d, want %d; diagnostic = %q", calls, tc.wantCalls, out.String())
			}
			if calls == 0 && out.String() != tc.wantLine {
				t.Fatalf("diagnostic = %q, want %q", out.String(), tc.wantLine)
			}
			if tc.name == "unknown_method" && !strings.Contains(out.String(), "unknown_install_path") {
				t.Fatalf("missing full diagnostic: %s", out.String())
			}
		})
	}
}

// publishedCheckFailure carries its provider envelope only behind
// PublicAdhocError, the way an ad hoc recovery error does.
type publishedCheckFailure struct{ protocol *transport.ProtocolError }

func (publishedCheckFailure) Error() string       { return "published refusal" }
func (publishedCheckFailure) PluginOwner() string { return "probe" }
func (f publishedCheckFailure) PublicAdhocError() *transport.ProtocolError {
	return f.protocol
}

// TestPluginSkewPlausibleForStrictRefusalKinds pins the strict-decoder refusal
// kinds as plausible build skew, while an unrelated INVALID_PARAMS refusal is
// not. Each plausible case must reach the build-version check output, whether
// the envelope is in the error chain or published behind PublicAdhocError.
func TestPluginSkewPlausibleForStrictRefusalKinds(t *testing.T) {
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{"adhoc_reference_invalid", true},
		{"strict_json_upgrade_required", true},
		{"adhoc_reference_expired", false},
		{"adhoc_reference_required", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			refusal := daemonproto.ErrorWithKind(transport.ProtocolCodeInvalid, "ad hoc reference refused", tc.kind)
			for label, err := range map[string]error{
				"chain":     ownedCheckFailure{refusal},
				"published": publishedCheckFailure{refusal},
			} {
				if got := pluginSkewPlausible(err, false); got != tc.want {
					t.Fatalf("pluginSkewPlausible(%s, %s) = %t; want %t", tc.kind, label, got, tc.want)
				}
			}
			var out bytes.Buffer
			calls := 0
			emitPluginFailureDiagnosticsWith(&out, publishedCheckFailure{refusal}, false, func(string) pluginCheckReport {
				calls++
				return pluginCheckReport{Outcome: PluginOutcomeAbsent, ExitCode: 3}
			})
			wantCalls := 0
			if tc.want {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("build inspections for %s = %d; want %d; output=%q", tc.kind, calls, wantCalls, out.String())
			}
		})
	}
}

func TestPluginFailureDiagnosticsOptOut(t *testing.T) {
	t.Setenv(plugincheck.DisableDiagnostics, "1")
	for _, code := range []string{"UNKNOWN_METHOD", "REVIEW_ROOT_REMOTE_UNREACHABLE"} {
		t.Run(code, func(t *testing.T) {
			var out bytes.Buffer
			emitPluginFailureDiagnosticsWith(&out, ownedCheckFailure{&transport.ProtocolError{Code: code}}, false, func(string) pluginCheckReport {
				t.Fatal("override performed scan")
				return pluginCheckReport{}
			})
			const want = "plugin build-version check: outcome=DISABLED reason=explicit_override (WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS=1); original failure retained\n"
			if out.String() != want {
				t.Fatalf("diagnostic = %q, want %q", out.String(), want)
			}
		})
	}
}

func TestPluginCheckStartupPreservesError(t *testing.T) {
	cause := ownedCheckFailure{}
	marked := &cliAppStartupError{cause: cause}
	if marked.Error() != cause.Error() || !errors.Is(marked, cause) || commandExitCode(marked) != 7 {
		t.Fatalf("startup annotation changed original error: %v", marked)
	}
}
