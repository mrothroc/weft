package maintenance_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/maintenance/internal/profiletest"
	"wefthq.dev/weft/internal/procidentity"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0OwnerProfilesProviderChild(t *testing.T) {
	const flag = "m0-owner-profile-provider"
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != flag {
		return
	}
	var selected profiletest.OwnerSelection
	if err := json.Unmarshal([]byte(args[len(args)-1]), &selected); err != nil {
		t.Fatal(err)
	}
	if err := profiletest.OwnerLegacyServe(t.Context(), selected); err != nil {
		t.Fatal(err)
	}
}

func TestM0OwnerProfilesComposition(t *testing.T) {
	root := profileRepository(t)
	for _, entry := range []struct{ pkg, name, call string }{
		{"profileattachments", "ThreeAttachments", "profiletest.OwnerFlow(t, false)"},
		{"profileattachments", "Framed", "profiletest.Framed(t)"},
		{"profileepochs", "MixedEpochs", "profiletest.OwnerFlow(t, true)"},
		{"profilerefusals", "Refusals", `profiletest.OwnerFlow(t, false, "refusals")`},
		{"profilereplay", "Replay", `profiletest.OwnerFlow(t, true, "replay")`},
	} {
		checkProfileAdapter(t, filepath.Join(root, "internal/daemon/maintenance", entry.pkg, "profiles_test.go"), "TestM0OwnerProfiles"+entry.name, entry.call)
	}
	flow := filepath.Join(root, "internal/daemon/maintenance/internal/profiletest/flow.go")
	calls := profileCalls(t, flow, "OwnerFlow")
	if calls["NoDescendantsCleanup"] != 1 {
		t.Fatal("owner-profile descendant cleanup observation omitted")
	}
	child := profileCalls(t, filepath.Join(root, "plugins/weft-local/maintenancecompose/owner_fixture_test.go"), "fixtureRun")
	for _, call := range []string{"pluginserver.RegisterInactiveM0Handlers", "pluginserver.NewServer", "server.Serve"} {
		if child[call] != 1 {
			t.Fatal("owner-profile provider bypassed production composition", call)
		}
	}
	backend := filepath.Join(root, "plugins/weft-local/pluginserver/bridge_maintenance_backend.go")
	if profileCalls(t, backend, "openLocked")["sqlite.OpenM0Provider"] != 1 {
		t.Fatal("owner-profile provider bypassed P07 opener")
	}
	if calls["NativeModes"] != 1 {
		t.Fatal("owner-profile census mode wiring bypassed")
	}
	for _, name := range []string{"OwnerFlow", "Framed"} {
		fn := profileFunction(t, flow, name)
		var registry, nativeBegin, providerBegin token.Pos
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch {
			case profileNodeText(t, call.Fun) == "maintenance.CheckM0BeginRegistries":
				registry = call.Pos()
			case profileNodeText(t, call.Fun) == "profileBeginNative":
				nativeBegin = call.Pos()
			case len(call.Args) > 1 && profileNodeText(t, call.Args[1]) == "public.MethodMaintenanceSessionBegin":
				providerBegin = call.Pos()
			}
			return true
		})
		if profileCalls(t, flow, name)["maintenance.CheckM0BeginRegistries"] != 1 || !providerBegin.IsValid() || registry >= providerBegin {
			t.Fatal("owner-profile Begin omitted ordered registry check", name)
		}
		if name == "OwnerFlow" && (!nativeBegin.IsValid() || registry >= nativeBegin || nativeBegin >= providerBegin) {
			t.Fatal("native fences must precede the second provider set")
		}
	}
}
func TestM0OwnerProfilesFullHostGate(t *testing.T) {
	for _, value := range []string{"", "1", "0", "true"} {
		spy := &nativeActionSpy{}
		reached := nativeProceed(spy, nativeFullHostGate(value))
		if value == "1" {
			if !reached || spy.skipped != "" || spy.failed != nil {
				t.Fatal("owner-profile enabled census gate did not reach body")
			}
		} else if reached || spy.skipped != fullHostDisabled || spy.failed != nil {
			t.Fatal("owner-profile disabled census gate passed instead of named skip")
		}
	}
}

func TestM0OwnerProfilesComparisonBasisIsPure(t *testing.T) {
	root := profileRepository(t)
	for _, file := range []string{"internal/daemon/escalation/maintenance_sources.go", "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go"} {
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		reviewed := 0
		ast.Inspect(parsed, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, arg := range call.Args {
				value, ok := arg.(*ast.Ident)
				if !ok || value.Name != "basis" {
					continue
				}
				function, ok := call.Fun.(*ast.Ident)
				if !ok || function.Name != "validateM0WitnessBindings" {
					t.Fatal("comparison basis left reviewed pure validator", file)
				}
				reviewed++
			}
			return true
		})
		if reviewed != 1 {
			t.Fatal("comparison basis pure delegation not observed", file)
		}
	}
}

type profileAbsentPort struct{}

func (profileAbsentPort) Call(_ context.Context, method string, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	if method == public.MethodMaintenanceProgress {
		return public.MaintenanceResult{}, sqliteguard.ErrConflict
	}
	return public.MaintenanceResult{Session: p.Session, Commands: []public.MaintenanceCommand{}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}}, nil
}
func TestM0OwnerProfilesAbsentPreparation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result public.MaintenanceResult
		err    error
		want   bool
	}{
		{name: "absent", want: true},
		{name: "command", result: public.MaintenanceResult{Commands: []public.MaintenanceCommand{{}}}},
		{name: "receipt", result: public.MaintenanceResult{Receipts: []public.MaintenanceReceipt{{}}}},
		{name: "unreadable", err: sqliteguard.ErrConflict},
	} {
		if got := profiletest.PreparationAbsent(tc.result, tc.err); got != tc.want {
			t.Fatalf("preparation absence decision changed %s: %v", tc.name, got)
		}
	}

	profiletest.AssertRefusal(t, profileAbsentPort{}, public.MaintenanceSession{}, "healthy", "missing-owner", nil)
}
func TestM0OwnerProfilesProviderCleanup(t *testing.T) {
	calls := profileCalls(t, filepath.Join(profileRepository(t), "internal/daemon/maintenance/internal/profiletest/profile.go"), "WithOwnerProfileProvider")
	if calls["t.Cleanup"] != 1 || calls["sync.OnceValue"] != 1 || calls["cmd.Wait"] != 1 {
		t.Fatal("provider cleanup registration/reap path changed")
	}
}
func TestM0OwnerProfilesProviderCleanupNative(t *testing.T) {
	own := filepath.Join(profileRepository(t), "internal/daemon/maintenance/owner_profiles_test.go")
	cleanup := filepath.Join(profileRepository(t), "internal/daemon/maintenance/internal/profiletest/cleanup.go")
	if profileCalls(t, cleanup, "ExerciseCleanup")["NoDescendantsCleanup"] != 1 || profileCalls(t, own, "TestM0OwnerHelperCleanupRuntime")["procidentity.CaptureIndependentTable"] != 1 {
		t.Fatal("cleanup matrix lost native census assertions")
	}
}

// Failure-only cleanup topology check; the native caller supplies an actual full
// cut. Unreadable/zombie descendants must never disappear from this observation.
func TestM0OwnerProfilesCleanupRows(t *testing.T) {
	// Pure topology control, not a synthetic replacement for the native census.
	rows := []procidentity.NativeProcess{
		{Process: execproc.ProcessIdentity{PID: 12, ParentPID: 11, Zombie: true}, ReadError: errors.New("pending reap")},
		{Process: execproc.ProcessIdentity{PID: 11, ParentPID: 10}},
		{Process: execproc.ProcessIdentity{PID: 10, ParentPID: 1}},
		{Process: execproc.ProcessIdentity{PID: 40, ParentPID: 50}},
	}
	got := profiletest.Descendants(rows, 10)
	if len(got) != 2 || got[0].Process.PID != 12 || !got[0].Process.Zombie || got[0].ReadError == nil || got[1].Process.PID != 11 {
		t.Fatalf("cleanup descendant observation lost live or zombie row: %+v", got)
	}
}

func TestMain(m *testing.M) {
	os.Exit(profiletest.OwnerFixtureMain(m.Run, admissionstore.New))
}

func ownerHelperScoped(ctx context.Context, request maintenance.ProjectCensusRequest, capture func(context.Context) (procidentity.IndependentTable, error), row procidentity.NativeProcess) error {
	return profiletest.CheckScopedProjectQuiescenceForTest(ctx, request, capture, []procidentity.NativeProcess{row})
}
func TestM0OwnerHelperCensusObstruction(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		initial := ownerNativeSelf(t)
		if initial.ReadError != nil {
			t.Fatal("BLOCKED: coherent native coordinator required", initial.ReadError)
		}
		profiletest.NoDescendantsCleanup(t)
		fixture := profiletest.NewOwnerProfileFixture(t, fullHost)
		cache := filepath.Join(t.TempDir(), "cache")
		if err := os.Mkdir(cache, 0700); err != nil {
			t.Fatal(err)
		}
		inventory, err := m0inventory.ObserveExecutables(t.Context(), initial.Identity.Exe, cache)
		if err != nil {
			t.Fatal(err)
		}
		table, err := procidentity.CaptureIndependentTable(t.Context())
		if err != nil {
			t.Fatal("BLOCKED native census", err)
		}
		request := maintenance.ProjectCensusRequest{SourceIdentity: fixture.Native.Identity, ProjectRoot: fixture.Native.Root, Coordinator: initial, Host: table.Host, Executables: inventory}
		if err = nativeCheck(t.Context(), fullHost, request, nil); err != nil {
			t.Fatal("helper before-child clear refused", err, "census cause:", censusCauseText(err))
		}
		var helperRow procidentity.NativeProcess
		err = profiletest.WithOwnerProfileProvider(t, fixture, func(port profiletest.ProfilePort) error {
			cmd := port.(*profiletest.FramedPort).Process
			native, err := procidentity.CaptureIndependentTable(t.Context())
			if err != nil {
				return err
			}
			for _, row := range native.Processes {
				if row.Process.PID == cmd.Process.Pid {
					helperRow = row
				}
			}
			if helperRow.Process.PID != cmd.Process.Pid || helperRow.ReadError != nil || helperRow.Process.Zombie || helperRow.Process.ParentPID != os.Getpid() || helperRow.UID != initial.UID || helperRow.Process.Birth == "" || helperRow.Process.Group != cmd.Process.Pid {
				t.Fatal("helper native row incoherent", helperRow, cmd.ProcessState)
			}
			t.Logf("helper row pid=%d birth=%s ppid=%d group=%d uid=%d exe=%s", helperRow.Process.PID, helperRow.Process.Birth, helperRow.Process.ParentPID, helperRow.Process.Group, helperRow.UID, helperRow.Identity.Exe)
			if !filepath.IsAbs(helperRow.Identity.Exe) || helperRow.Identity.Exe != cmd.Path {
				t.Fatalf("helper native executable path differs from absolute launch: exe=%q launch=%q", helperRow.Identity.Exe, cmd.Path)
			}
			match, err := inventory.Matches(t.Context(), helperRow.Identity.Exe)
			if err != nil || match {
				t.Fatal("helper image incorrectly matched host inventory", match, err)
			}
			childInfo, err := os.Stat(helperRow.Identity.Exe)
			if err != nil {
				return err
			}
			hostInfo, err := os.Stat(initial.Identity.Exe)
			if err != nil {
				return err
			}
			childBytes, err := os.ReadFile(helperRow.Identity.Exe)
			if err != nil {
				return err
			}
			hostBytes, err := os.ReadFile(initial.Identity.Exe)
			if err != nil {
				return err
			}
			if os.SameFile(childInfo, hostInfo) || sha256.Sum256(childBytes) == sha256.Sum256(hostBytes) {
				t.Fatal("helper image was not separately compiled")
			}
			capture := func(ctx context.Context) (procidentity.IndependentTable, error) {
				table, e := procidentity.CaptureIndependentTable(ctx)
				return table, e /* helper census retains complete native cut */
			}
			if fullHost {
				err = maintenance.CheckProjectQuiescence(t.Context(), request)
			} else {
				err = ownerHelperScoped(t.Context(), request, capture, helperRow)
			}
			var refusal *transport.ProtocolError
			want := "maintenance_quiescence_unproven pid=" + strconv.Itoa(cmd.Process.Pid)
			if !errors.As(err, &refusal) || refusal.Code != "CONFLICT" || refusal.Message != want {
				t.Fatal("helper obstruction did not name own child", want, err, "census cause:", censusCauseText(err))
			}
			mode := "scoped"
			if fullHost {
				mode = "full-host"
			}
			t.Logf("REACHED: helper obstruction mode=%s pid=%d", mode, cmd.Process.Pid)
			if !fullHost {
				missing := func(ctx context.Context) (procidentity.IndependentTable, error) {
					table, e := capture(ctx)
					rows := []procidentity.NativeProcess{}
					for _, row := range table.Processes {
						if row.Process.PID != helperRow.Process.PID {
							rows = append(rows, row)
						}
					}
					table.Processes = rows
					return table, e
				}
				err = ownerHelperScoped(t.Context(), request, missing, helperRow)
				if err == nil || !strings.Contains(err.Error(), "required fixture anchor changed") {
					t.Fatal("helper census missing required row accepted", err)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		after, err := procidentity.CaptureIndependentTable(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range after.Processes {
			if row.Process.PID == helperRow.Process.PID {
				t.Fatal("joined helper identity not absent", row)
			}
		}
		if err = nativeCheck(t.Context(), fullHost, request, nil); err != nil {
			t.Fatal("helper after-child clear refused", err, "census cause:", censusCauseText(err))
		}
	})
}

func TestM0OwnerHelperCleanupRuntime(t *testing.T) {
	if _, err := procidentity.CaptureIndependentTable(t.Context()); err != nil {
		t.Error("BLOCKED native cleanup census", err)
	}
	profiletest.ExerciseCleanup(t)
}
