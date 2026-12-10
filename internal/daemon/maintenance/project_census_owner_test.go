package maintenance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/internal/profiletest"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/sqliteguard"
)

func ownerNativeSelf(t *testing.T) procidentity.NativeProcess {
	t.Helper()
	table, err := procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Fatalf("BLOCKED: native independent table unavailable: %v", err)
	}
	for _, row := range table.Processes {
		if row.Process.PID == os.Getpid() {
			return row
		}
	}
	t.Fatal("native self row absent")
	return procidentity.NativeProcess{}
}
func TestProjectCensusArgv0CoherenceParity(t *testing.T) {
	row := ownerNativeSelf(t)
	if row.ReadError != nil || row.Argv0 == "" || row.Argv0 != os.Args[0] {
		t.Fatal("native argv0 not captured from actual vector", row.Argv0, row.ReadError)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Argv0") || strings.Contains(string(raw), "argv0") {
		t.Fatal("advisory argv0 escaped native JSON boundary")
	}
}
func TestProjectCensusAdvisoryFault(t *testing.T) {
	kind := os.Getenv("CENSUS_ARGV_FAULT")
	if strings.HasPrefix(kind, "linux-") && runtime.GOOS != "linux" {
		t.Fatal("BLOCKED: Linux native argv fixture requires a Linux host")
	}
	if strings.HasPrefix(kind, "darwin-") && runtime.GOOS != "darwin" {
		t.Fatal("BLOCKED: Darwin native argv fixture requires a Darwin host")
	}
	t.Setenv("CENSUS_ARGV_TARGET_PID", "")
	t.Setenv("CENSUS_ARGV_TARGET_BIRTH", "")
	t.Setenv("CENSUS_ARGV_TARGET_UID", "")
	before := ownerNativeSelf(t)
	if before.ReadError != nil || before.Argv0 == "" {
		t.Fatalf("BLOCKED: initial coherent argv0 required: %v", before.ReadError)
	}
	if kind == "" {
		if before.Argv0 != os.Args[0] {
			t.Fatal("native argv0 mismatch")
		}
		return
	}
	t.Setenv("CENSUS_ARGV_TARGET_PID", strconv.Itoa(before.Process.PID))
	t.Setenv("CENSUS_ARGV_TARGET_BIRTH", before.Process.Birth)
	t.Setenv("CENSUS_ARGV_TARGET_UID", strconv.FormatInt(before.UID, 10))
	after := ownerNativeSelf(t)
	message := map[string]string{"darwin-birth": "Darwin argv0 birth guard missed", "darwin-uid": "argv0 seed UID guard missed", "linux-uid": "Linux argv0 UID guard missed", "linux-birth": "Linux argv0 birth guard missed"}[kind]
	if message == "" {
		t.Fatal("unknown fault fixture", kind)
	}
	if after.ReadError == nil {
		t.Fatal(message)
	}
	if after.Argv0 != "" {
		t.Fatal("argv0 survived ReadError", after.Argv0)
	}
	if after.Process.PID != before.Process.PID || after.Process.Birth != before.Process.Birth || after.UID != before.UID {
		t.Fatal("advisory changed identity semantics")
	}
}

func TestProjectCensusNativePublicPreconditionPID(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		initial := ownerNativeSelf(t)
		if initial.ReadError != nil {
			t.Fatalf("BLOCKED: coherent native coordinator required: %v", initial.ReadError)
		}
		base := t.TempDir()
		project := filepath.Join(base, "project")
		home := filepath.Join(base, "home")
		cache := filepath.Join(base, "cache")
		for _, dir := range []string{filepath.Join(project, ".weft/plugins"), filepath.Join(home, ".weft/plugins"), cache} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		inventory, err := plugin.ObserveExecutableInventory(t.Context(), initial.Identity.Exe, cache)
		if err != nil {
			t.Fatal(err)
		}
		request := maintenance.ProjectCensusRequest{SourceIdentity: "fixture-source", ProjectRoot: project, Coordinator: initial, Host: procidentityHost(t), Executables: inventory}
		nativeClearControls(t, fullHost, request)
		source, err := os.Executable()
		if err != nil {
			t.Fatal("running test executable unavailable", err)
		}
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		binary := filepath.Join(project, ".weft/plugins/census-child")
		directory, err := os.OpenRoot(filepath.Dir(binary))
		if err != nil {
			t.Fatal(err)
		}
		// The trailer prevents a host-inventory match; current macOS kills relocated platform binaries at exec.
		if err = directory.WriteFile(filepath.Base(binary), append(data, []byte("\nweft-census-distinct-child\n")...), 0700); err != nil {
			t.Fatal(err)
		}
		if err = directory.Close(); err != nil {
			t.Fatal(err)
		}
		ownerRequireTrailerDistinct(t, inventory, binary)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// Match projectCensusNativeChild in project_census_child_construction_test.go:
		// the existing TestM0ProjectCensusNativeChild helper waits for stdin EOF.
		child := exec.CommandContext(ctx, binary, "-test.run=^TestM0ProjectCensusNativeChild$", "--", "m0-native-child")
		execproc.ConfigureCommand(child)
		lifetime := startCensusChild(t, child, cancel)
		var row procidentity.NativeProcess
		var snapshot procidentity.IndependentTable
		ready := false
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			snapshot, err = procidentity.CaptureIndependentTable(t.Context())
			if err != nil {
				t.Fatalf("BLOCKED: native readiness capture: %v", err)
			}
			for _, candidate := range snapshot.Processes {
				if candidate.Process.PID == child.Process.Pid {
					row = candidate
				}
			}
			if row.Process.Zombie {
				t.Fatalf("native public fixture died: %+v; %s", row, lifetime.exitEvidence())
			}
			if row.ReadError == nil && row.Process.Birth != "" && row.Process.ParentPID == os.Getpid() {
				expected, e1 := os.Stat(binary)
				actual, e2 := os.Stat(row.Identity.Exe)
				if e1 == nil && e2 == nil && os.SameFile(expected, actual) {
					ready = true
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !ready || row.Process.PID != child.Process.Pid || row.ReadError != nil || row.Process.ParentPID != os.Getpid() || row.Process.Group != child.Process.Pid {
			t.Fatalf("native child readiness/group not established: pid=%d ready=%v observed=%+v", child.Process.Pid, ready, row)
		}
		if hit, e := inventory.Matches(t.Context(), row.Identity.Exe); hit || e != nil {
			t.Fatal("child is not a distinct image", hit, e)
		}
		if err = os.Remove(binary); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(binary); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("native fixture was not unlinked", err)
		}
		request.Host = snapshot.Host
		p := public.MaintenanceRequest{OperationID: "current-operation", Sources: []public.MaintenanceSource{{Identity: "fixture-source"}}}
		p.Session.SessionID = "current-session"
		if fullHost {
			err = maintenance.ProjectQuiescencePrecondition(t.Context(), request)(public.MethodMaintenanceSessionBegin, p)
		} else {
			err = nativeCheck(t.Context(), false, request, []procidentity.NativeProcess{row})
		}
		var refused *transport.ProtocolError
		if !errors.As(err, &refused) {
			t.Fatal("native public precondition admitted deleted known location", err)
		}
		want := "pid=" + strconv.Itoa(child.Process.Pid)
		if !strings.Contains(refused.Message, want) {
			t.Fatalf("own child refusal not established: want %s got %s; cause=%v", want, refused.Message, err)
		}
		if !fullHost {
			return
		}
		raw, err := json.Marshal(refused.Details)
		if err != nil {
			t.Fatal(err)
		}
		details, err := public.DecodeMaintenanceErrorDetails(refused.Code, raw)
		if err != nil || details.OperationID != p.OperationID || details.SessionID != p.Session.SessionID {
			t.Fatal("public refusal correlation lost", details, err)
		}
	})
}

// Reuse the existing native-child protocol, never a relocated Apple platform image.
func ownerDistinctChild(t *testing.T, inventory *plugin.ExecutableInventory, binary, argv0 string, distinct bool) (procidentity.NativeProcess, *censusChild) {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(binary), 0700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.OpenRoot(filepath.Dir(binary))
	if err != nil {
		t.Fatal(err)
	}
	// Distinct whole-file digest without relocating a platform-signed executable.
	if distinct {
		data = append(data, []byte("\nweft-census-distinct-child\n")...)
	}
	if err = directory.WriteFile(filepath.Base(binary), data, 0700); err != nil {
		t.Fatal(err)
	}
	if err = directory.Close(); err != nil {
		t.Fatal(err)
	}
	if distinct {
		ownerRequireTrailerDistinct(t, inventory, binary)
	}
	ctx, cancel := context.WithCancel(t.Context())
	// Same argv as projectCensusNativeChild; the existing helper blocks on stdin EOF.
	child := exec.CommandContext(ctx, binary, "-test.run=^TestM0ProjectCensusNativeChild$", "--", "m0-native-child")
	child.Args[0] = argv0
	execproc.ConfigureCommand(child)
	lifetime := startCensusChild(t, child, cancel)
	deadline := time.Now().Add(5 * time.Second)
	var last procidentity.NativeProcess
	for time.Now().Before(deadline) {
		table, err := procidentity.CaptureIndependentTable(t.Context())
		if err != nil {
			t.Fatalf("BLOCKED: native child capture unavailable: %v", err)
		}
		for _, row := range table.Processes {
			if row.Process.PID != child.Process.Pid {
				continue
			}
			last = row
			if row.Process.Zombie {
				t.Fatalf("native fixture died: %+v; %s", row, lifetime.exitEvidence())
			}
			expected, e1 := os.Stat(binary)
			actual, e2 := os.Stat(row.Identity.Exe)
			if row.ReadError == nil && row.Process.ParentPID == os.Getpid() && row.Process.Group == child.Process.Pid && row.Process.Birth != "" && row.Argv0 == argv0 && e1 == nil && e2 == nil && os.SameFile(expected, actual) {
				return row, lifetime
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("native fixture readiness not established: %+v", last)
	return last, lifetime
}

func TestProjectCensusDeletedNativeEvidence(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		for _, kind := range []string{"component-name", "ordinary-name", "spoofed-argv0", "location-exe", "location-argv0", "whole-entry-old-cache", "previous-home-cache", "renamed-unlisted", "symlink-location", "case-location", "bind-subtree"} {
			t.Run(kind, func(t *testing.T) {
				if kind == "bind-subtree" && !nativeProceed(t, nativePlatform(runtime.GOOS)) {
					return
				}
				self := ownerNativeSelf(t)
				if self.ReadError != nil {
					t.Fatalf("BLOCKED: coherent native self required: %v", self.ReadError)
				}
				base := t.TempDir()
				project := filepath.Join(base, "project")
				home := filepath.Join(base, "home")
				cache := filepath.Join(base, "selected-cache")
				for _, dir := range []string{filepath.Join(project, ".weft/plugins"), filepath.Join(home, ".weft/plugins"), cache} {
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("HOME", home)
				inventory, err := plugin.ObserveExecutableInventory(t.Context(), self.Identity.Exe, cache)
				if err != nil {
					t.Fatal(err)
				}
				names, err := inventory.CensusBinaryNames(t.Context(), project)
				if err != nil {
					t.Fatal(err)
				}
				// Independently derive this installed component name from its existing manifest owner.
				embedded, err := plugin.DiscoverEmbedded()
				if err != nil {
					t.Fatal(err)
				}
				component := ""
				for _, dp := range embedded {
					if dp.Manifest.Transport == "stdio" {
						component = filepath.Base(dp.Manifest.Binary)
						break
					}
				}
				if component == "" {
					t.Fatal("component source empty")
				}
				ordinary := "census-unlisted-distinct-child"
				for _, name := range names {
					if strings.EqualFold(name, ordinary) {
						t.Fatal("ordinary fixture collides with inventory")
					}
				}
				binary := filepath.Join(base, "outside", ordinary)
				argv0 := filepath.Join(base, "outside", "ordinary-argv")
				wantExeName, wantArgvName, wantExeLocation, wantArgvLocation := false, false, false, false
				switch kind {
				case "component-name":
					binary = filepath.Join(base, "outside", component)
					wantExeName = true
				case "spoofed-argv0":
					argv0 = filepath.Join(base, "outside", component)
					wantArgvName = true
				case "location-exe":
					binary = filepath.Join(project, ".weft/plugins", ordinary)
					wantExeLocation = true
				case "location-argv0":
					argv0 = filepath.Join(project, ".weft/plugins", "ordinary-argv")
					wantArgvLocation = true
				case "whole-entry-old-cache":
					binary = filepath.Join(base, "cache-B", "component", "old-digest", "bin", component)
					wantExeName = true
				case "previous-home-cache":
					binary = filepath.Join(base, "previous-home", ".weft", "cache", "bundled-plugins", "component", "old-digest", "bin", component)
					wantExeName = true
				}

				if kind == "symlink-location" {
					selected := filepath.Join(project, ".weft/plugins")
					target := filepath.Join(base, "resolved-plugins")
					if err = os.Mkdir(target, 0700); err != nil {
						t.Fatal(err)
					}
					if err = os.Remove(selected); err != nil {
						t.Fatal(err)
					}
					if err = os.Symlink(target, selected); err != nil {
						t.Fatal(err)
					}
					binary = filepath.Join(target, ordinary)
					wantExeLocation = true
				}
				if kind == "case-location" {
					root := filepath.Join(project, ".weft/plugins")
					variant := filepath.Join(project, ".weft/PLUGINS")
					a, e1 := os.Stat(root)
					b, e2 := os.Stat(variant)
					if !nativeProceed(t, nativeCase(a, b, e1, e2)) {
						return
					}
					argv0 = filepath.Join(variant, "ordinary-argv")
					wantArgvLocation = true
				}
				if kind == "bind-subtree" {
					source := filepath.Join(project, ".weft/plugins", "source")
					alias := filepath.Join(base, "outside-alias")
					for _, dir := range []string{source, alias} {
						if err = os.Mkdir(dir, 0700); err != nil {
							t.Fatal(err)
						}
					}
					if !ownedBind(t, source, alias) {
						return
					}
					binary = filepath.Join(alias, component)
					wantExeName = true
				}
				request := maintenance.ProjectCensusRequest{SourceIdentity: "fixture-source", ProjectRoot: project, Coordinator: self, Host: procidentityHost(t), Executables: inventory}
				nativeClearControls(t, fullHost, request)
				row, lifetime := ownerDistinctChild(t, inventory, binary, argv0, true)
				if hit, err := inventory.Matches(t.Context(), row.Identity.Exe); err != nil || hit {
					t.Fatal("native control shares known image", hit, err)
				}
				if kind == "whole-entry-old-cache" || kind == "previous-home-cache" {
					ownerCacheMarker(t, binary, component)
				}
				// Fresh matcher has never observed a positive for this path.
				match := inventory.CensusMatcher()
				if err = os.Remove(binary); err != nil {
					t.Fatal(err)
				}
				if kind == "whole-entry-old-cache" || kind == "previous-home-cache" {
					if err = os.RemoveAll(filepath.Dir(filepath.Dir(binary))); err != nil {
						t.Fatal(err)
					}
				}
				if _, err = os.Stat(binary); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("native child not deleted", err)
				}
				after, err := procidentity.CaptureIndependentTable(t.Context())
				if err != nil {
					t.Fatalf("BLOCKED: native post-unlink capture: %v", err)
				}
				found := false
				for _, current := range after.Processes {
					if current.Process.PID == row.Process.PID {
						if current.Process.Zombie {
							t.Fatalf("native child died after unlink: %+v; %s", current, lifetime.exitEvidence())
						}
						if current.Process.Zombie || current.ReadError != nil || current.Process.Birth != row.Process.Birth || current.UID != row.UID || current.Argv0 != row.Argv0 {
							t.Fatalf("native child changed after unlink: %+v", current)
						}
						row = current
						found = true
					}
				}
				if !found {
					t.Fatal("native deleted child disappeared")
				}
				known, err := match(t.Context(), row.Identity.Exe)
				var origin interface{ MissingCensusExecutable() string }
				if known || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &origin) || origin.MissingCensusExecutable() != row.Identity.Exe {
					t.Fatal("native deletion lacks candidate provenance", known, err)
				}
				contains, err := inventory.CensusLocations(t.Context(), project)
				if err != nil {
					t.Fatal(err)
				}
				for _, probe := range []struct {
					path string
					want bool
				}{{row.Identity.Exe, wantExeLocation}, {row.Argv0, wantArgvLocation}} {
					hit, err := contains(t.Context(), probe.path)
					if err != nil || hit != probe.want {
						t.Fatal("native location control masked", probe.path, hit, err)
					}
				}
				nameHit := func(path string) bool {
					for _, name := range names {
						base := filepath.Base(path)
						if runtime.GOOS == "linux" {
							base = strings.TrimSuffix(base, " (deleted)")
						}
						if strings.EqualFold(base, name) {
							return true
						}
					}
					return false
				}
				if nameHit(row.Identity.Exe) != wantExeName || nameHit(row.Argv0) != wantArgvName {
					t.Fatal("native name isolation lost", names, row.Identity.Exe, row.Argv0)
				}
				t.Logf("pid=%d parent=%d group=%d birth=%s known=false candidateENOENT=true exeName=%v argv0Name=%v exeLocation=%v argv0Location=%v", row.Process.PID, row.Process.ParentPID, row.Process.Group, row.Process.Birth, wantExeName, wantArgvName, wantExeLocation, wantArgvLocation)
				// The ordinary/renamed controls prove owner negatives, NOT full-machine foreignness:
				// their real live parent is the positive coordinator. Private replay pins both cases.
				err = nativeCheck(t.Context(), fullHost, request, []procidentity.NativeProcess{row})
				var refused *transport.ProtocolError
				if !errors.As(err, &refused) {
					t.Fatal("native target admitted", err)
				}
				want := "pid=" + strconv.Itoa(row.Process.PID)
				if !strings.Contains(refused.Message, want) {
					t.Fatalf("BLOCKED: another native obstruction precedes target: want %s got %s", want, refused.Message)
				}
			})
		}
	})
}

func procidentityHost(t *testing.T) public.ProcessHostIdentity {
	t.Helper()
	table, err := procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Fatalf("BLOCKED: native host unavailable: %v", err)
	}
	return table.Host
}

func TestProjectCensusMatcherEACCESNative(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		self := ownerNativeSelf(t)
		base := t.TempDir()
		parent := filepath.Join(base, "private")
		if err := os.Mkdir(parent, 0700); err != nil {
			t.Fatal(err)
		}
		inventory, err := plugin.ObserveExecutableInventory(t.Context(), self.Identity.Exe, filepath.Join(base, "absent-cache"))
		if err != nil {
			t.Fatal(err)
		}
		project := filepath.Join(base, "project")
		home := filepath.Join(base, "home")
		for _, dir := range []string{filepath.Join(project, ".weft/plugins"), filepath.Join(home, ".weft/plugins")} {
			if err = os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		request := maintenance.ProjectCensusRequest{SourceIdentity: "fixture-source", ProjectRoot: project, Coordinator: self, Host: procidentityHost(t), Executables: inventory}
		nativeClearControls(t, fullHost, request)
		row, _ := ownerDistinctChild(t, inventory, filepath.Join(parent, "ordinary-child"), filepath.Join(base, "ordinary-argv"), true)
		if err = os.Chmod(parent, 0000); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Chmod(parent, 0700); err != nil {
				t.Error(err)
			}
		}()
		if _, err = os.Stat(row.Identity.Exe); !nativeProceed(t, nativeDenied(err)) {
			return
		}
		hit, err := inventory.CensusMatcher()(t.Context(), row.Identity.Exe)
		if hit || !errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) {
			t.Fatal("native EACCES evidence changed", hit, err)
		}
		err = nativeCheck(t.Context(), fullHost, request, []procidentity.NativeProcess{row})
		var refused *transport.ProtocolError
		if !errors.As(err, &refused) {
			t.Fatal("native EACCES target admitted", err)
		}
		want := "pid=" + strconv.Itoa(row.Process.PID)
		if !strings.Contains(refused.Message, want) {
			t.Fatalf("BLOCKED: another native obstruction precedes target: want %s got %s", want, refused.Message)
		}
	})
}

func TestProjectCensusKnownCopiesAndUnlink(t *testing.T) {
	self := ownerNativeSelf(t)
	base := t.TempDir()
	inventory, err := plugin.ObserveExecutableInventory(t.Context(), self.Identity.Exe, filepath.Join(base, "absent-cache"))
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(base, "renamed-known-copy")
	row, _ := ownerDistinctChild(t, inventory, binary, binary, false)
	match := inventory.CensusMatcher()
	if known, err := match(t.Context(), row.Identity.Exe); err != nil || !known {
		t.Fatal("live renamed image lost identity", known, err)
	}
	if err = os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if known, err := match(t.Context(), row.Identity.Exe); !known || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("previous positive path forgotten", known, err)
	}
}

func ownerCacheMarker(t *testing.T, binary, component string) {
	t.Helper()
	entry := filepath.Dir(filepath.Dir(binary))
	manifest := []byte(fmt.Sprintf("name: census-fixture\nversion: 1.0.0\ntransport: stdio\nbinary: bin/%s\ncomponents:\n  gates:\n    enabled: true\n", component))
	if err := os.WriteFile(filepath.Join(entry, "plugin.yaml"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	checksums := map[string]string{}
	for _, name := range []string{"plugin.yaml", "bin/" + component} {
		raw, err := os.ReadFile(filepath.Join(entry, name))
		if err != nil {
			t.Fatal(err)
		}
		checksums["staged/census-fixture/"+name] = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	digest, err := plugin.BundledChecksumDigest("census-fixture", checksums)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := json.Marshal(map[string]any{"version": "1.0.0", "content_digest": digest, "checksums": checksums})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(entry, ".weft-materialized.json"), marker, 0600); err != nil {
		t.Fatal(err)
	}
}

// Check the written file BEFORE launch, independently of the running-child assertion.
func ownerRequireTrailerDistinct(t *testing.T, inventory *plugin.ExecutableInventory, written string) {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatalf("fixture precondition: locate host executable: %v", err)
	}
	host, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("fixture precondition: read host executable: %v", err)
	}
	copyBytes, err := os.ReadFile(written)
	if err != nil {
		t.Fatalf("fixture precondition: read written trailer copy: %v", err)
	}
	if sha256.Sum256(host) == sha256.Sum256(copyBytes) {
		t.Fatal("fixture precondition: trailer copy matches the host executable SHA256; trailer is absent")
	}
	match, err := inventory.Matches(t.Context(), written)
	if err != nil {
		t.Fatalf("fixture precondition: inspect written trailer copy with host inventory: %v", err)
	}
	if match {
		t.Fatal("fixture precondition: trailer copy matches the host inventory digest; the digest may no longer cover the whole file")
	}
}

func TestM0NativePreparedObservations(t *testing.T) {
	f := profiletest.NewM0NativeFixture(t)
	result, err := f.Owner.Prepare(t.Context(), f.Request)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Prepared || len(result.Sources) != 3 || result.Session.Epoch != "0" {
		t.Fatal("native preparation lost source set", result)
	}
	for _, source := range result.Sources {
		if len(source.Payload.Data) > 4096 {
			t.Fatal("source reference is not small")
		}
		if strings.HasPrefix(source.SourceID, "adhoc:") {
			_, _, size, e := escalation.DecodeM0WitnessReference(source.Payload)
			if e != nil || size == 0 {
				t.Fatal("witness reference lost original", e)
			}
		}
	}
	ordinary, err := escalation.OpenMigrationOwner(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := ordinary.Close(); e != nil {
			t.Error(e)
		}
	}()
	p := f.Request
	p.Prepare = false
	p.Sources = result.Sources
	p.Targets = []public.MaintenanceTarget{p.Session.Target}
	if err = ordinary.PreflightMaintenance(public.MethodMaintenanceSessionBegin, p); err == nil {
		t.Fatal("default complete profile enabled")
	}
}
func TestM0WitnessArtifactMatchesInspection(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		f := profiletest.NewM0NativeFixture(t)
		f.FullHost = fullHost
		testM0WitnessArtifact(t, f)
	})
}
func testM0WitnessArtifact(t *testing.T, f *profiletest.M0NativeFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	prepared, err := f.Owner.Prepare(ctx, f.Request)
	if err != nil {
		t.Fatal(err)
	}
	prepare := f.Request
	prepare.Payload = prepared.Payload
	prepare.Session.Plan.Digest = prepared.Payload.Digest
	prepare.Sources = prepared.Sources
	prepare.Targets = []public.MaintenanceTarget{prepare.Session.Target}
	manifest, err := public.MaintenanceManifestDigest(prepare.Session.Plan.PlanID, prepare.Sources, prepare.Targets)
	if err != nil {
		t.Fatal(err)
	}
	prepare.Session.Plan.ManifestDigest = manifest
	plan, err := escalation.DecodeM0Plan(prepare.Payload)
	if err != nil {
		t.Fatal(err)
	}
	err = f.Owner.WithPreparedObservation(ctx, plan, prepare, func(ctx context.Context) error {
		return m0inventory.WithWitnessExport(ctx, f.Cfg, "", func(digest string, payload public.MaintenancePayload) error {
			rows, e := maintenance.DecodeSourceRows(payload)
			if e != nil {
				return e
			}
			f.Active = &escalation.M0Observation{Source: public.MaintenanceSource{SourceID: rows.SourceID, SchemaDigest: rows.SchemaDigest, LogicalDigest: digest, PreconditionsClear: true}, Pages: []public.MaintenancePayload{payload}, EvidenceDigest: digest, Total: 2}
			defer func() { f.Active = nil }()
			begin := prepare
			begin.Prepare = false
			begin.Limit = 0
			begin.OperationID = "begin"
			session, e := f.Owner.BeginMaintenanceSession(ctx, plan, begin)
			if e != nil {
				return e
			}
			original, e := session.OriginalSessionResult(ctx, public.MethodMaintenanceSessionBegin, begin)
			if e != nil {
				return e
			}
			var witness public.MaintenanceSource
			for _, source := range prepared.Sources {
				if strings.HasPrefix(source.SourceID, "adhoc:") {
					witness = source
				}
			}
			opBytes, e := json.Marshal([]string{original.Session.SessionID, original.Session.Plan.PlanID, original.Session.Plan.ManifestDigest, witness.SourceID})
			if e != nil {
				return e
			}
			snapshot := public.MaintenanceRequest{Version: 1, Session: original.Session, OperationID: "m0ws:" + public.MaintenanceBytesDigest(opBytes), Payload: witness.SnapshotRequest, MaxBytes: 1024}
			if e = f.Owner.PreflightMaintenance(public.MethodMaintenanceSnapshot, snapshot); e != nil {
				return e
			}
			result, e := session.Execute(ctx, public.MethodMaintenanceSnapshot, snapshot)
			if e != nil {
				return e
			}
			snapshot.ArtifactID = result.Artifacts[0].ArtifactID
			chunks := []public.MaintenanceArtifact{}
			actual := []byte{}
			for snapshot.Offset < result.Artifacts[0].SizeBytes {
				read, e := f.Owner.ReadRetainedArtifact(ctx, snapshot)
				if e != nil {
					return e
				}
				chunk := read.Artifacts[0]
				chunks = append(chunks, chunk)
				actual = append(actual, chunk.Data...)
				snapshot.Offset += uint64(len(chunk.Data))
			}
			if e = (sqliteguard.SnapshotArtifact{Digest: payload.Digest}).VerifyChunks(result.Artifacts[0], chunks); e != nil {
				return e
			}
			if !bytes.Equal(actual, payload.Data) {
				t.Fatal("witness artifact publication changed inspected bytes")
			}
			var history public.MaintenanceSource
			for _, source := range prepared.Sources {
				if strings.HasPrefix(source.SourceID, "history:") {
					history = source
				}
			}
			imageRequest := public.MaintenanceRequest{Version: 1, Session: original.Session, OperationID: "history-snapshot", Payload: history.SnapshotRequest, MaxBytes: 1024}
			if e = f.Owner.PreflightMaintenance(public.MethodMaintenanceSnapshot, imageRequest); e != nil {
				return e
			}
			imageResult, e := session.Execute(ctx, public.MethodMaintenanceSnapshot, imageRequest)
			if e != nil {
				return e
			}
			if len(imageResult.Artifacts) != 1 || imageResult.Artifacts[0].Format != "sqlite-image-v1" {
				t.Fatal("native WAL image missing")
			}
			stateQuery := public.MaintenanceRequest{Version: 1, Session: original.Session, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 1, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
			count := 0
			for {
				view, e := f.Owner.ReadM0Views(ctx, stateQuery)
				if e != nil {
					return e
				}
				if len(view.Sources) != 1 {
					t.Fatal("native owner view missing")
				}
				inventory := public.MaintenanceRequest{Version: 1, Session: original.Session, Payload: view.Sources[0].InventoryRequest, SnapshotID: view.SnapshotID, Limit: 64}
				if e = f.Owner.PreflightMaintenance(public.MethodMaintenanceSourceInventory, inventory); e != nil {
					return e
				}
				dataset := ""
				for {
					page, e := f.Owner.ReadInventory(ctx, inventory)
					if e != nil {
						return e
					}
					if len(page.Exports) != 1 {
						t.Fatal("native owner page missing")
					}
					if dataset != "" && dataset != page.Exports[0].DatasetDigest {
						t.Fatal("dataset changed across pages")
					}
					dataset = page.Exports[0].DatasetDigest
					if page.NextCursor == "" {
						if !page.Exports[0].Complete {
							t.Fatal("native complete export missing")
						}
						break
					}
					if page.Exports[0].Complete {
						t.Fatal("prefix certified complete")
					}
					inventory.Cursor = page.NextCursor
					inventory.OperationID = ""
				}
				count++
				if view.NextCursor == "" {
					break
				}
				stateQuery.Cursor = view.NextCursor
			}
			if count != 4 {
				t.Fatalf("native views=%d, want history/admission/proof/witness", count)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestM0WitnessArtifactMeasuredCases(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		for _, shape := range []profiletest.M0FixtureShape{
			{Name: "fresh-genesis"}, {Name: "pre-enrollment-absence", Absent: true}, {Name: "drained-history-reopened", Transitions: 10},
			{Name: "legacy-origin", Legacy: true}, {Name: "empty-legacy-origin", Legacy: true, Empty: true},
			{Name: "deep-runtime-fresh", Long: true}, {Name: "deep-runtime-legacy", Legacy: true, Long: true, Transitions: 10},
			{Name: "operator-layout-4149", Legacy: true, Long: true, Operator: true, Transitions: 10},
			{Name: "long-path-5089", Legacy: true, Long: true, Operator: true, Boundary: true, Transitions: 10},
			{Name: "valid-whitespace-8337", Whitespace: 4097},
		} {
			t.Run(shape.Name, func(t *testing.T) {
				f := profiletest.NewM0NativeFixtureShape(t, shape)
				f.FullHost = fullHost
				prepared, err := f.Owner.Prepare(t.Context(), f.Request)
				if err != nil {
					t.Fatal(err)
				}
				for _, source := range prepared.Sources {
					if strings.HasPrefix(source.SourceID, "adhoc:") {
						_, _, size, e := escalation.DecodeM0WitnessReference(source.Payload)
						if e != nil {
							t.Fatal(e)
						}
						t.Logf("actual original export bytes=%d historical case=%s", size, shape.Name)
						if (shape.Operator || shape.Whitespace > 0) && size <= 4096 {
							t.Fatal("large witness fixture no longer reproduces measured shape")
						}
					}
				}
				testM0WitnessArtifact(t, f)
			})
		}
	})
}
func TestM0WitnessTransportEnvelopeLimits(t *testing.T) {
	f := profiletest.NewM0NativeFixture(t)
	result, err := f.Owner.Prepare(t.Context(), f.Request)
	if err != nil {
		t.Fatal(err)
	}
	var reference public.MaintenancePayload
	for _, source := range result.Sources {
		if strings.HasPrefix(source.SourceID, "adhoc:") {
			reference = source.Payload
		}
	}
	rows, err := maintenance.DecodeSourceRows(reference)
	if err != nil {
		t.Fatal(err)
	}
	rows.RecordFormats[1] = "unknown-reference"
	malformed, err := maintenance.EncodeSourceRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = escalation.DecodeM0WitnessReference(malformed); err == nil {
		t.Fatal("malformed witness reference accepted")
	}
	oversized := public.MaintenancePayload{Format: maintenance.SourceRowsFormat, Data: bytes.Repeat([]byte(" "), (1<<20)+1)}
	oversized.Digest = public.MaintenanceBytesDigest(oversized.Data)
	if _, _, _, err = escalation.DecodeM0WitnessReference(oversized); err == nil {
		t.Fatal("over-envelope witness reference accepted")
	}
}

func TestM0WALImageAndOwnerExports(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		f := profiletest.NewM0NativeFixtureShape(t, profiletest.M0FixtureShape{Name: "paged-wal", Rows: 70})
		f.FullHost = fullHost
		testM0WitnessArtifact(t, f)
	})
}
func TestM0SessionProofIsNonRecursive(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		f := profiletest.NewM0NativeFixture(t)
		f.FullHost = fullHost
		testM0WitnessArtifact(t, f)
	})
}
func TestM0NativePreparedPagedCapture(t *testing.T) {
	f := profiletest.NewM0NativeFixtureShape(t, profiletest.M0FixtureShape{Name: "paged", Rows: 70})
	prepared, err := f.Owner.Prepare(t.Context(), f.Request)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.Sources) != 3 {
		t.Fatal("paged capture lost a source")
	}
}

func TestM0FixtureRepository(t *testing.T) {
	root := profiletest.M0FixtureRepository(t)
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil || !strings.Contains(string(mod), "module wefthq.dev/weft\n") {
		t.Fatal("fixture module locator lost", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "internal/testutil/adhoclegacy/journal.sql"))
	if err != nil || len(raw) == 0 {
		t.Fatal("fixture legacy script locator lost", err)
	}
}

func TestProjectCensusBindMountQualification(t *testing.T) {
	alias := filepath.Join(t.TempDir(), "alias")
	for _, capability := range []string{"0", "unavailable"} {
		attempts, body := 0, 0
		spy := &nativeActionSpy{}
		attempt := func() bindAttempt {
			attempts++
			return bindAttempt{started: true, code: 0, effect: true, alias: alias, callerCaps: capability}
		}
		if nativeProceed(spy, qualifyBindAttempt(attempt())) {
			body++
		}
		if attempts != 1 || body != 1 || spy.skipped != "" || spy.failed != nil {
			t.Fatal("available bind without caller capability skipped", capability)
		}
	}
	hint := "       dmesg(1) may have more information after failed mount system call.\n"
	for _, tc := range []struct {
		code    int
		message string
	}{{32, "permission denied"}, {32, "must be superuser to use mount"}, {1, "operation permitted for root only"}} {
		for _, suffix := range []string{"", hint} {
			if tc.code == 1 && suffix != "" {
				continue
			}
			q := qualifyBindAttempt(bindAttempt{started: true, code: tc.code, err: errors.New("mount failed"), alias: alias, stderr: "mount: " + alias + ": " + tc.message + ".\n" + suffix})
			spy := &nativeActionSpy{}
			if nativeProceed(spy, q) || spy.failed != nil || spy.skipped != mountUnavailable {
				t.Fatal("bind mount prerequisite did not skip")
			}
		}
	}
	for _, errno := range []error{syscall.EACCES, syscall.EPERM} {
		spy := &nativeActionSpy{}
		if nativeProceed(spy, qualifyBindAttempt(bindAttempt{err: errno, code: -1, alias: alias})) || spy.skipped != mountUnavailable || spy.failed != nil {
			t.Fatal("bind mount prerequisite did not skip")
		}
	}
	for _, bad := range []bindAttempt{
		{started: true, code: 32, err: errors.New("failed"), alias: alias},
		{started: true, code: 32, err: errors.New("failed"), alias: alias, stderr: "mount: /wrong: permission denied.\n"},
		{started: true, code: 1, err: errors.New("failed"), alias: alias, stderr: "mount: " + alias + ": permission denied.\n"},
		{started: true, code: 32, err: errors.New("failed"), alias: alias, stderr: "mount: " + alias + ": permission denied.\nextra\n"},
		{started: true, code: -1, err: context.Canceled, alias: alias}, {err: syscall.EIO, code: -1, alias: alias},
		{started: true, code: 0, alias: alias},
	} {
		spy := &nativeActionSpy{}
		if nativeProceed(spy, qualifyBindAttempt(bad)) || spy.skipped != "" || spy.failed == nil {
			t.Fatal("unexpected bind mount setup error skipped")
		}
	}
}

type bindAttempt struct {
	err                               error
	started, effect                   bool
	code                              int
	stdout, stderr, alias, callerCaps string
}

func qualifyBindAttempt(r bindAttempt) nativePrerequisite {
	if r.err == nil && r.started && r.code == 0 && r.effect {
		return nativePrerequisite{}
	}
	if r.err != nil && !r.started && r.code == -1 && (errors.Is(r.err, syscall.EACCES) || errors.Is(r.err, syscall.EPERM)) {
		return nativePrerequisite{reason: mountUnavailable}
	}
	if r.err != nil && r.started && !r.effect && r.stdout == "" && filepath.IsAbs(r.alias) {
		hint := "       dmesg(1) may have more information after failed mount system call.\n"
		for _, text := range []string{"permission denied", "must be superuser to use mount", "operation permitted for root only"} {
			code := 32
			if text == "operation permitted for root only" {
				code = 1
			}
			line := "mount: " + r.alias + ": " + text + ".\n"
			if r.code == code && (r.stderr == line || code == 32 && r.stderr == line+hint) {
				return nativePrerequisite{reason: mountUnavailable}
			}
		}
	}
	return nativePrerequisite{err: fmt.Errorf("ambiguous or failed bind attempt: code=%d err=%v stdout=%q stderr=%q", r.code, r.err, r.stdout, r.stderr)}
}
func ownedBind(t *testing.T, source, alias string) bool {
	t.Helper()
	token := os.Getenv("CENSUS_PRIVATE_MOUNT_NAMESPACE")
	ns := ""
	var err error
	if token != "" {
		ns, err = os.Readlink("/proc/self/ns/mnt")
	}
	if !nativeProceed(t, nativeToken(token, ns, err)) {
		return false
	}
	a, e1 := os.Stat(source)
	b, e2 := os.Stat(alias)
	if e1 != nil || e2 != nil || !a.IsDir() || !b.IsDir() || os.SameFile(a, b) {
		t.Fatal("invalid owned bind setup", e1, e2)
	}
	helper, err := exec.LookPath("mount")
	if err != nil {
		t.Fatal("bind helper lookup", err)
	}
	cmd := exec.CommandContext(t.Context(), helper, "--bind", source, alias)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	r := bindAttempt{err: cmd.Run(), started: cmd.Process != nil, code: -1, alias: alias, stdout: stdout.String(), stderr: stderr.String(), callerCaps: "unavailable"}
	if cmd.ProcessState != nil {
		r.code = cmd.ProcessState.ExitCode()
	}
	after, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil || ns != after {
		t.Fatal("bind namespace changed", err)
	}
	x, e1 := os.Stat(source)
	y, e2 := os.Stat(alias)
	if e1 != nil || e2 != nil || !os.SameFile(a, x) {
		t.Fatal("bind operands changed", e1, e2)
	}
	r.effect = os.SameFile(x, y)
	if r.effect {
		t.Cleanup(func() {
			// Detach, never a plain umount: the kernel can still hold the reaped
			// child's last reference to this mount for a few milliseconds, so a
			// plain umount is refused as busy. The namespace is private, and the
			// alias must stop showing the source at once.
			out, e := exec.Command("umount", "--lazy", alias).CombinedOutput()
			x, e1 := os.Stat(source)
			y, e2 := os.Stat(alias)
			if e != nil || e1 != nil || e2 != nil || os.SameFile(x, y) {
				t.Errorf("owned bind cleanup: %v %s (%v %v)", e, out, e1, e2)
			}
		})
	} else if !os.SameFile(b, y) {
		t.Fatal("bind alias changed")
	}
	if raw, e := os.ReadFile("/proc/self/status"); e == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "CapEff:") {
				r.callerCaps = strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
			}
		}
	}
	t.Logf("bind helper=%s argv=%q callerCapEff=%s code=%d effect=%v stdout=%q stderr=%q", helper, cmd.Args, r.callerCaps, r.code, r.effect, r.stdout, r.stderr)
	return nativeProceed(t, qualifyBindAttempt(r))
}
