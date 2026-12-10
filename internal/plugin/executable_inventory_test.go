package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"wefthq.dev/weft/internal/plugin/bundled"
)

func executableInventoryFixture(t *testing.T) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	host := filepath.Join(root, "host-image")
	cache := filepath.Join(root, "cache")
	entry := filepath.Join(cache, "fixture", "retained")
	binary := filepath.Join(entry, "bin", "runner")
	if err := os.MkdirAll(filepath.Dir(binary), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("name: fixture\nversion: 1.0.0\ntransport: stdio\nbinary: bin/runner\ncomponents:\n  gates:\n    enabled: true\n")
	files := map[string][]byte{host: []byte("host executable"), binary: []byte("plugin executable"), filepath.Join(entry, "plugin.yaml"): manifest}
	for name, body := range files {
		if err := os.WriteFile(name, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	checksums := map[string]string{}
	for _, name := range []string{"plugin.yaml", "bin/runner"} {
		digest, err := fileSHA256(filepath.Join(entry, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		checksums["staged/fixture/"+name] = digest
	}
	digest, err := BundledChecksumDigest("fixture", checksums)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(materializedMarker{Version: "1.0.0", ContentDigest: digest, Checksums: checksums})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(entry, materializedMarkerName), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return host, cache, binary
}
func TestM0ExecutableInventoryIdentityAndCopies(t *testing.T) {
	host, cache, binary := executableInventoryFixture(t)
	inventory, err := ObserveExecutableInventory(t.Context(), host, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{host, binary} {
		data, e := os.ReadFile(name)
		if e != nil {
			t.Fatal(e)
		}
		directory := t.TempDir()
		root, e := os.OpenRoot(directory)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if e := root.Close(); e != nil {
				t.Error(e)
			}
		})
		copyPath := filepath.Join(directory, "another-name")
		if e = root.WriteFile("another-name", data, 0600); e != nil {
			t.Fatal(e)
		}
		match, e := inventory.Matches(t.Context(), copyPath)
		if e != nil || !match {
			t.Fatal("renamed image lost identity", match, e)
		}
	}
	foreign := filepath.Join(t.TempDir(), "host-image")
	if err = os.WriteFile(foreign, []byte("different executable"), 0600); err != nil {
		t.Fatal(err)
	}
	if match, e := inventory.Matches(t.Context(), foreign); e != nil || match {
		t.Fatal("name mistaken for identity", match, e)
	}
	// Observation must not depend on a second filesystem open using the old name.
	if err = os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if _, e := inventory.Matches(t.Context(), binary); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("missing image silently classified", e)
	}
}
func TestM0ExecutableInventoryRefusesPartialCache(t *testing.T) {
	for _, name := range []string{"binary-changed", "marker-missing", "manifest-changed", "alias", "canceled"} {
		t.Run(name, func(t *testing.T) {
			host, cache, binary := executableInventoryFixture(t)
			entry := filepath.Dir(filepath.Dir(binary))
			ctx := t.Context()
			switch name {
			case "binary-changed":
				if e := os.WriteFile(binary, []byte("different"), 0600); e != nil {
					t.Fatal(e)
				}
			case "marker-missing":
				if e := os.Remove(filepath.Join(entry, materializedMarkerName)); e != nil {
					t.Fatal(e)
				}
			case "manifest-changed":
				raw, e := os.ReadFile(filepath.Join(entry, "plugin.yaml"))
				if e != nil {
					t.Fatal(e)
				}
				root, e := os.OpenRoot(entry)
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() {
					if e := root.Close(); e != nil {
						t.Error(e)
					}
				})
				if e = root.WriteFile("plugin.yaml", append(raw, []byte("description: modified\n")...), 0600); e != nil {
					t.Fatal(e)
				}
			case "alias":
				if e := os.Symlink(entry, filepath.Join(cache, "fixture", "alias")); e != nil {
					t.Fatal(e)
				}
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if _, e := ObserveExecutableInventory(ctx, host, cache); e == nil {
				t.Fatal("partial executable evidence accepted")
			}
		})
	}
}
func TestM0ExecutableInventoryExistingOnly(t *testing.T) {
	root := t.TempDir()
	host := filepath.Join(root, "host")
	cache := filepath.Join(root, "absent-cache")
	if err := os.WriteFile(host, []byte(strings.Repeat("h", 64)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ObserveExecutableInventory(t.Context(), host, cache); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(cache); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("observation created cache", err)
	}
}

func TestM0ExecutableInventoryOtherCacheRoot(t *testing.T) {
	host, _, binary := executableInventoryFixture(t)
	inventory, err := ObserveExecutableInventory(t.Context(), host, filepath.Join(t.TempDir(), "other-cache"))
	if err != nil {
		t.Fatal(err)
	}
	match, err := inventory.Matches(t.Context(), binary)
	if err != nil || !match {
		t.Fatal("native candidate's own cache owner was ignored", match, err)
	}
}

func TestM0ExecutableInventoryRefusesHostReplacement(t *testing.T) {
	host, cache, _ := executableInventoryFixture(t)
	inventory, err := ObserveExecutableInventory(t.Context(), host, cache)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(filepath.Dir(host))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := root.Close(); e != nil {
			t.Error(e)
		}
	})
	if err = root.WriteFile("replacement", []byte("new installed image"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = root.Rename("replacement", filepath.Base(host)); err != nil {
		t.Fatal(err)
	}
	if _, err = inventory.Matches(t.Context(), host); err == nil {
		t.Fatal("stale installed reference made the new host foreign")
	}
}

type censusOwnerViews interface {
	CensusBinaryNames(context.Context, string) ([]string, error)
	CensusLocations(context.Context, string) (func(context.Context, string) (bool, error), error)
}
type censusOwnerFixture struct {
	inventory                  *ExecutableInventory
	project, home, cache, host string
}

func censusWrite(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if err = directory.WriteFile(filepath.Base(path), body, 0600); err != nil {
		t.Fatal(err)
	}
	if err = directory.Close(); err != nil {
		t.Fatal(err)
	}
}
func censusFixture(t *testing.T) censusOwnerFixture {
	t.Helper()
	base := t.TempDir()
	f := censusOwnerFixture{project: filepath.Join(base, "project"), home: filepath.Join(base, "home"), cache: filepath.Join(base, "cache"), host: filepath.Join(base, "captured-host")}
	for _, dir := range []string{filepath.Join(f.project, ".weft", "plugins"), filepath.Join(f.home, ".weft", "plugins"), f.cache} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	censusWrite(t, f.host, []byte("owned captured executable image"))
	t.Setenv("HOME", f.home)
	f.observe(t)
	return f
}
func (f *censusOwnerFixture) observe(t *testing.T) {
	t.Helper()
	var err error
	f.inventory, err = ObserveExecutableInventory(t.Context(), f.host, f.cache)
	if err != nil {
		t.Fatal(err)
	}
}
func (f censusOwnerFixture) views(t *testing.T) censusOwnerViews {
	t.Helper()
	v, ok := any(f.inventory).(censusOwnerViews)
	if !ok {
		t.Fatal("census owner views missing")
	}
	return v
}
func censusManifest(name, binary string) []byte {
	return fmt.Appendf(nil, "name: %s\nversion: 1.0.0\ntransport: stdio\nbinary: %q\ncomponents:\n  gates:\n    enabled: true\n", name, binary)
}
func censusRequireName(t *testing.T, names []string, want string) {
	t.Helper()
	if !slices.Contains(names, want) {
		t.Fatalf("frozen basename missing: %s in %v", want, names)
	}
}
func TestProjectCensusNameBasenames(t *testing.T) {
	f := censusFixture(t)
	censusWrite(t, filepath.Join(f.project, ".weft/plugins/disk/plugin.yaml"), censusManifest("disk", "bin/census-disk-tool"))
	censusWrite(t, filepath.Join(f.home, ".weft/plugins/disk/plugin.yaml"), censusManifest("disk", "libexec/shadowed-tool"))
	pm := fmt.Appendf(nil, `{"name":"platform","version":"1.0.0","transport":"stdio","entry_point":"fallback","components":{"gates":{"enabled":true}},"platforms":{"%s/%s":{"binary_path":"libexec/census-platform-tool"}}}`, runtime.GOOS, runtime.GOARCH)
	censusWrite(t, filepath.Join(f.project, ".weft/plugins/platform/plugin.json"), pm)
	names, err := f.views(t).CensusBinaryNames(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range []string{f.host, "bin/census-disk-tool", "libexec/shadowed-tool", "libexec/census-platform-tool"} {
		want := decl[strings.LastIndex(decl, "/")+1:]
		censusRequireName(t, names, want)
	}
	if slices.Contains(names, "bin/census-disk-tool") {
		t.Fatal("raw binary path in frozen set")
	}
	raw, err := bundled.FS.ReadFile("staged/weft-local/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	censusRequireName(t, names, manifest.Binary[strings.LastIndex(manifest.Binary, "/")+1:])
}
func TestProjectCensusRetainedCacheBasename(t *testing.T) {
	f := censusFixture(t)
	host, cache, _ := executableInventoryFixture(t)
	var err error
	f.inventory, err = ObserveExecutableInventory(t.Context(), host, cache)
	if err != nil {
		t.Fatal(err)
	}
	names, err := f.views(t).CensusBinaryNames(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	censusRequireName(t, names, "runner")
}
func TestProjectCensusStagedNameUnion(t *testing.T) {
	source := fstest.MapFS{
		"staged/first/plugin.yaml":  &fstest.MapFile{Data: censusManifest("same-plugin", "bin/census-stage-one")},
		"staged/second/plugin.yaml": &fstest.MapFile{Data: censusManifest("same-plugin", "libexec/census-stage-two")},
	}
	names, err := censusRawStagedNames(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"census-stage-one", "census-stage-two"} {
		if !slices.Contains(names, want) {
			t.Fatalf("compiled staged basename lost: %s", want)
		}
	}
}
func censusMissingRoot(t *testing.T, user bool, message string) {
	t.Helper()
	f := censusFixture(t)
	root := filepath.Join(f.project, ".weft/plugins")
	if user {
		root = filepath.Join(f.home, ".weft/plugins")
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	entries, absent, directErr := censusDiscoveryEntries(t.Context(), root)
	if directErr != nil || !absent || len(entries) != 0 {
		t.Fatalf("%s: entries=%v absent=%v err=%v", message, entries, absent, directErr)
	}
	names, err := f.views(t).CensusBinaryNames(t.Context(), f.project)
	if err != nil {
		t.Fatalf("%s: %v", message, err)
	}
	censusRequireName(t, names, filepath.Base(f.host))
	contains, err := f.views(t).CensusLocations(t.Context(), f.project)
	if err != nil {
		t.Fatalf("%s: locations: %v", message, err)
	}
	if hit, err := contains(t.Context(), filepath.Join(root, "deleted-tool")); err != nil || !hit {
		t.Fatalf("absent known location forgotten: %v %v", hit, err)
	}
}
func TestProjectCensusMissingProjectDiscoveryRoot(t *testing.T) {
	censusMissingRoot(t, false, "missing project discovery root refused")
}
func TestProjectCensusMissingUserDiscoveryRoot(t *testing.T) {
	censusMissingRoot(t, true, "missing user discovery root refused")
}
func TestProjectCensusUnreadableDiscoveryRoot(t *testing.T) {
	f := censusFixture(t)
	root := filepath.Join(f.project, ".weft/plugins")
	if _, err := os.ReadDir(root); err != nil {
		t.Fatal("discovery root baseline", err)
	}
	if err := os.Chmod(root, 0100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := os.Chmod(root, 0700); e != nil {
			t.Error(e)
		}
	})
	_, proof := os.ReadDir(root)
	if !censusPermissionProceed(t, proof) {
		return
	}
	_, absent, directErr := censusDiscoveryEntries(t.Context(), root)
	if directErr == nil || absent {
		t.Fatal("unreadable discovery root treated absent", absent, directErr)
	}
	_, err := f.views(t).CensusBinaryNames(t.Context(), f.project)
	if err == nil {
		t.Fatal("unreadable discovery root treated absent")
	}
}
func TestProjectCensusMissingDiscoveryParent(t *testing.T) {
	for _, user := range []bool{false, true} {
		t.Run(fmt.Sprint(user), func(t *testing.T) {
			f := censusFixture(t)
			root := filepath.Join(f.project, ".weft/plugins")
			if user {
				root = filepath.Join(f.home, ".weft/plugins")
			}
			if err := os.RemoveAll(filepath.Dir(root)); err != nil {
				t.Fatal(err)
			}
			_, absent, directErr := censusDiscoveryEntries(t.Context(), root)
			if directErr == nil || absent {
				t.Fatal("missing discovery parent treated absent", absent, directErr)
			}
			_, err := f.views(t).CensusBinaryNames(t.Context(), f.project)
			if err == nil {
				t.Fatal("missing discovery parent treated absent")
			}
		})
	}
}
func TestProjectCensusCapturedHostNameInvariant(t *testing.T) {
	f := censusFixture(t)
	for _, base := range []string{f.project, f.home} {
		if err := os.Remove(filepath.Join(base, ".weft/plugins")); err != nil {
			t.Fatal(err)
		}
	}
	names, err := f.views(t).CensusBinaryNames(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 || !slices.Contains(names, filepath.Base(f.host)) {
		t.Fatal("captured host basename missing", names)
	}
}
func TestProjectCensusInvalidNameSources(t *testing.T) {
	for _, binary := range []string{"", ".", "..", "bin/.", "bin/..", "bin/", "bin/\x00tool"} {
		t.Run(fmt.Sprintf("%q", binary), func(t *testing.T) {
			f := censusFixture(t)
			censusWrite(t, filepath.Join(f.project, ".weft/plugins/bad/plugin.yaml"), censusManifest("bad", binary))
			if _, err := f.views(t).CensusBinaryNames(t.Context(), f.project); err == nil {
				t.Fatal("invalid source basename accepted", binary)
			}
		})
	}
}
func TestProjectCensusDiscoveryRootShapeAndRaces(t *testing.T) {
	for _, shape := range []string{"file", "dangling", "symlink", "invalid", "parent-unreadable"} {
		t.Run(shape, func(t *testing.T) {
			f := censusFixture(t)
			root := filepath.Join(f.project, ".weft/plugins")
			switch shape {
			case "file":
				if err := os.Remove(root); err != nil {
					t.Fatal(err)
				}
				censusWrite(t, root, []byte("file"))
			case "dangling":
				if err := os.Remove(root); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), root); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(root); err != nil {
					t.Fatal(err)
				}
				target := t.TempDir()
				censusWrite(t, filepath.Join(target, "tool/plugin.yaml"), censusManifest("tool", "bin/linked-tool"))
				if err := os.Symlink(target, root); err != nil {
					t.Fatal(err)
				}
			case "invalid":
				censusWrite(t, filepath.Join(root, "bad/plugin.yaml"), []byte("not: [valid"))
			case "parent-unreadable":
				if _, err := os.ReadDir(filepath.Dir(root)); err != nil {
					t.Fatal("discovery parent baseline", err)
				}
				if err := os.Chmod(filepath.Dir(root), 0100); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if e := os.Chmod(filepath.Dir(root), 0700); e != nil {
						t.Error(e)
					}
				})
				if _, err := os.ReadDir(filepath.Dir(root)); !censusPermissionProceed(t, err) {
					return
				}
			}
			names, err := f.views(t).CensusBinaryNames(t.Context(), f.project)
			if shape == "symlink" {
				if err != nil {
					t.Fatal(err)
				}
				censusRequireName(t, names, "linked-tool")
			} else if err == nil {
				t.Fatal("unresolved discovery root accepted", shape)
			}
		})
	}
}
func censusLocation(t *testing.T, f censusOwnerFixture, path, message string, want bool) {
	t.Helper()
	if message == "symlink resolved membership lost" || message == "case location membership lost" {
		root, e := censusRootLocation(t.Context(), projectPluginDirectory(f.project), true)
		if e != nil {
			t.Fatal(e)
		}
		resolved, prefix, e := censusResolveLocation(path)
		if e != nil {
			t.Fatal(e)
		}
		relative, e := filepath.Rel(root.lexical, path)
		if e != nil || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			t.Fatal("location fixture reached lexical branch")
		}
		if message == "case location membership lost" {
			rel, e := filepath.Rel(root.resolved, resolved)
			if e != nil || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				t.Fatal("case fixture reached resolved branch")
			}
			info, e := os.Stat(prefix)
			if e != nil || !os.SameFile(root.info, info) {
				t.Fatal("case fixture lacks native identity proof", e)
			}
		}
		hit, e := root.contains(path, resolved, prefix)
		if e != nil || !hit {
			t.Fatalf("%s: inside=%v err=%v", message, hit, e)
		}
	}
	contains, err := f.views(t).CensusLocations(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	hit, err := contains(t.Context(), path)
	if err != nil || hit != want {
		t.Fatalf("%s: inside=%v err=%v", message, hit, err)
	}
}
func TestProjectCensusSymlinkedLocation(t *testing.T) {
	f := censusFixture(t)
	alias := filepath.Join(f.project, ".weft/plugins")
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	real := t.TempDir()
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	censusLocation(t, f, filepath.Join(real, "deleted"), "symlink resolved membership lost", true)
}
func TestProjectCensusSymlinkDotDot(t *testing.T) {
	f := censusFixture(t)
	root := filepath.Join(f.project, ".weft/plugins")
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(child, alias); err != nil {
		t.Fatal(err)
	}
	path := alias + "/../deleted"
	censusLocation(t, f, path, "symlink traversal order lost", true)
	contains, err := f.views(t).CensusLocations(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = contains(t.Context(), filepath.Join(t.TempDir(), "gone")+"/../deleted"); err == nil {
		t.Fatal("missing prefix dotdot accepted")
	}
}
func TestProjectCensusLocationPrefixCollision(t *testing.T) {
	f := censusFixture(t)
	path := filepath.Join(f.project, ".weft/plugins-other/deleted")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	censusLocation(t, f, path, "location prefix collision refused", false)
}
func TestProjectCensusHostExactFile(t *testing.T) {
	f := censusFixture(t)
	censusLocation(t, f, f.host+"-other", "host exact-file boundary widened", false)
	censusLocation(t, f, f.host, "host exact-file boundary lost", true)
}
func TestProjectCensusLocationCase(t *testing.T) {
	f := censusFixture(t)
	root := filepath.Join(f.project, ".weft/plugins")
	variant := strings.TrimSuffix(root, "plugins") + "PLUGINS"
	a, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(variant)
	if !censusCaseProceed(t, a, b, nil, err) {
		return
	}
	censusLocation(t, f, variant+"/deleted", "case location membership lost", true)
}
func TestProjectCensusPositivePathMemory(t *testing.T) {
	f := censusFixture(t)
	path := filepath.Join(t.TempDir(), "copy")
	raw, err := os.ReadFile(f.host)
	if err != nil {
		t.Fatal(err)
	}
	censusWrite(t, path, raw)
	match := f.inventory.CensusMatcher()
	if known, err := match(t.Context(), path); !known || err != nil {
		t.Fatal(known, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if known, err := match(t.Context(), path); !known || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("previous positive path forgotten", known, err)
	}
}
func TestProjectCensusBasenameHelper(t *testing.T) {
	got, err := censusBinaryBasename("bin/census-disk-tool")
	if err != nil || got != "census-disk-tool" {
		t.Fatalf("frozen basename missing: census-disk-tool; got %q %v", got, err)
	}
}

func TestProjectCensusPostMatchUnlink(t *testing.T) {
	f := censusFixture(t)
	path := filepath.Join(t.TempDir(), "copy")
	raw, err := os.ReadFile(f.host)
	if err != nil {
		t.Fatal(err)
	}
	censusWrite(t, path, raw)
	match := f.inventory.censusMatcher(func(ctx context.Context, path string) (bool, error) {
		known, err := f.inventory.Matches(ctx, path)
		if err != nil || !known {
			t.Fatal(known, err)
		}
		if err = os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return known, nil
	})
	if known, err := match(t.Context(), path); !known || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("same-lookup positive discarded", known, err)
	}
}
func TestProjectCensusPositiveReplacement(t *testing.T) {
	f := censusFixture(t)
	path := filepath.Join(t.TempDir(), "copy")
	raw, err := os.ReadFile(f.host)
	if err != nil {
		t.Fatal(err)
	}
	censusWrite(t, path, raw)
	match := f.inventory.CensusMatcher()
	if hit, err := match(t.Context(), path); !hit || err != nil {
		t.Fatal(hit, err)
	}
	censusWrite(t, path, []byte("foreign replacement"))
	if hit, err := match(t.Context(), path); !hit || err == nil {
		t.Fatal("remembered positive became negative", hit, err)
	}
}
func TestProjectCensusNameSourceFailure(t *testing.T) {
	f := censusFixture(t)
	censusWrite(t, filepath.Join(f.project, ".weft/plugins/first/plugin.yaml"), censusManifest("first", "bin/first"))
	censusWrite(t, filepath.Join(f.home, ".weft/plugins/bad/plugin.yaml"), []byte("bad: ["))
	if names, err := f.views(t).CensusBinaryNames(t.Context(), f.project); err == nil || names != nil {
		t.Fatal("partial name source escaped", names, err)
	}
}

func TestProjectCensusDiscoveryRootRaces(t *testing.T) {
	for _, kind := range []string{"disappear", "appear", "file", "parent-swap"} {
		t.Run(kind, func(t *testing.T) {
			f := censusFixture(t)
			root := filepath.Join(f.project, ".weft/plugins")
			if os.Getenv("CENSUS_ROOT_FAULTS") != "1" {
				entries, absent, err := censusDiscoveryEntries(t.Context(), root)
				if err != nil || absent || len(entries) != 0 {
					t.Fatal("healthy root observation failed", entries, absent, err)
				}
				return
			}
			if kind == "appear" || kind == "parent-swap" {
				if err := os.Remove(root); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("CENSUS_ROOT_TARGET", root)
			t.Setenv("CENSUS_ROOT_RACE", kind)
			_, absent, err := censusDiscoveryEntries(t.Context(), root)
			if err == nil || absent {
				t.Fatalf("changed root observation accepted: %s absent=%v err=%v", kind, absent, err)
			}
		})
	}
}

func censusProductionAST(t *testing.T, name string) *ast.File {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("test source unavailable")
	}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(here), name), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return file
}
func TestProjectCensusOwnerComposition(t *testing.T) {
	var order []string
	for _, decl := range censusProductionAST(t, "executable_inventory.go").Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "contains" {
			continue
		}
		for _, statement := range fn.Body.List {
			condition, ok := statement.(*ast.IfStmt)
			if !ok {
				continue
			}
			ident, ok := condition.Cond.(*ast.Ident)
			if !ok {
				continue
			}
			if ident.Name != "lexicalHit" && ident.Name != "resolvedHit" && ident.Name != "identityHit" {
				continue
			}
			order = append(order, ident.Name)
			if len(condition.Body.List) != 1 {
				t.Fatal("location proof is not terminal")
			}
			result, ok := condition.Body.List[0].(*ast.ReturnStmt)
			if !ok || len(result.Results) != 2 {
				t.Fatal("location proof is not a direct return")
			}
		}
	}
	if !slices.Equal(order, []string{"lexicalHit", "resolvedHit", "identityHit"}) {
		t.Fatal("location proof ordering changed", order)
	}
	for _, decl := range censusProductionAST(t, "discovery.go").Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "censusRawStagedNames" {
			continue
		}
		ast.Inspect(fn, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if name, ok := call.Fun.(*ast.Ident); ok && (name.Name == "dedupeStagedByName" || name.Name == "stagedBundledInventory") {
					t.Fatal("staged names selected before union")
				}
			}
			if field, ok := node.(*ast.SelectorExpr); ok && field.Sel.Name == "Name" {
				if name, ok := field.X.(*ast.Ident); ok && name.Name == "manifest" {
					t.Fatal("staged names filtered by plugin name")
				}
			}
			return true
		})
	}
}

func TestProjectCensusOtherCacheLocation(t *testing.T) {
	f := censusFixture(t)
	_, _, binary := executableInventoryFixture(t)
	contains, err := f.views(t).CensusLocations(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	if hit, err := contains(t.Context(), binary+"-deleted"); err != nil || !hit {
		t.Fatal("surviving owner cache location forgotten", hit, err)
	}
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if hit, err := contains(t.Context(), binary); !hit && err == nil {
		t.Fatal("incomplete owner cache evidence admitted")
	}
}
func TestProjectCensusAbsentLocationCaseUncertainty(t *testing.T) {
	f := censusFixture(t)
	root := projectPluginDirectory(f.project)
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	contains, err := f.views(t).CensusLocations(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	variant := filepath.Join(filepath.Dir(root), "PLUGINS", "deleted")
	if hit, err := contains(t.Context(), variant); !hit && err == nil {
		t.Fatal("unresolved absent location case admitted")
	}
}

func TestProjectCensusNameSources(t *testing.T) {
	f := censusFixture(t)
	host, cache, _ := executableInventoryFixture(t)
	var err error
	f.inventory, err = ObserveExecutableInventory(t.Context(), host, cache)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := DiscoverEmbedded()
	if err != nil || len(embedded) == 0 {
		t.Fatal("embedded source unavailable", err)
	}
	for _, entry := range []struct{ root, name, binary string }{
		{f.project, "shadow", "bin/project-shadow"}, {f.home, "shadow", "bin/user-shadow"},
		{f.project, embedded[0].Manifest.Name, "bin/embedded-override"},
	} {
		body := strings.ReplaceAll(string(censusManifest(entry.name, entry.binary)), "enabled: true", "enabled: false")
		censusWrite(t, filepath.Join(entry.root, ".weft/plugins", entry.name, "plugin.yaml"), []byte(body))
	}
	httpBody := []byte("name: http-only\nversion: 1.0.0\ntransport: http\nendpoint: http://127.0.0.1:1\ncomponents:\n  gates:\n    enabled: true\n")
	censusWrite(t, filepath.Join(f.project, ".weft/plugins/http/plugin.yaml"), httpBody)
	before := censusSourceSnapshot(t, f.project, f.home, cache)
	names, err := f.inventory.CensusBinaryNames(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"project-shadow", "user-shadow", "embedded-override", "runner", filepath.Base(host)} {
		if !slices.Contains(names, want) {
			t.Fatal("shadowed executable name lost", want, names)
		}
	}
	for _, dp := range embedded {
		if dp.Manifest.Transport == "stdio" {
			censusRequireName(t, names, filepath.Base(dp.Manifest.Binary))
		}
	}
	if after := censusSourceSnapshot(t, f.project, f.home, cache); before != after {
		t.Fatal("name observation changed source metadata")
	}
}

// Include bytes, modes and mtimes; the read-only views must not materialize or repair.
func censusSourceSnapshot(t *testing.T, roots ...string) string {
	t.Helper()
	var out strings.Builder
	for _, root := range roots {
		directory, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			fmt.Fprintf(&out, "%s %s %d %d\n", path, info.Mode(), info.Size(), info.ModTime().UnixNano())
			if info.Mode().IsRegular() {
				relative, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				raw, err := directory.ReadFile(relative)
				if err != nil {
					return err
				}
				fmt.Fprintf(&out, "%x\n", raw)
			}
			return nil
		})
		if closeErr := directory.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

func TestProjectCensusStagedSourceErrors(t *testing.T) {
	for _, body := range []fstest.MapFS{
		{},
		{"staged/one/plugin.yaml": &fstest.MapFile{Data: censusManifest("one", "bin/good")}, "staged/two/no-manifest": &fstest.MapFile{}},
		{"staged/one/plugin.yaml": &fstest.MapFile{Data: censusManifest("one", "bin/good")}, "staged/two/plugin.yaml": &fstest.MapFile{Data: []byte("name: [invalid")}},
	} {
		names, err := censusRawStagedNames(t.Context(), body)
		if err == nil || len(names) != 0 {
			t.Fatal("partial staged source escaped", names, err)
		}
	}
}

func TestProjectCensusPreviousRootDeletedEntry(t *testing.T) {
	f := censusFixture(t)
	// B is an old, now-unselected home-default cache; delete its WHOLE entry/marker.
	oldHome := t.TempDir()
	entry := filepath.Join(oldHome, ".weft", "cache", "bundled-plugins", "old", "digest")
	candidate := filepath.Join(entry, "bin", "weft-local")
	censusWrite(t, candidate, []byte("old entry"))
	if err := os.RemoveAll(filepath.Join(oldHome, ".weft")); err != nil {
		t.Fatal(err)
	}
	names, err := f.inventory.CensusBinaryNames(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	censusRequireName(t, names, filepath.Base(candidate)) // independently declared staged component
	contains, err := f.inventory.CensusLocations(t.Context(), f.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{candidate, filepath.Join(oldHome, "ordinary-argv")} {
		if hit, err := contains(t.Context(), path); err != nil || hit {
			t.Fatal("previous-root name control has location evidence", hit, err)
		}
	}
}

func TestProjectCensusEnumeratedSourceVanishing(t *testing.T) {
	for _, kind := range []string{"entry", "manifest"} {
		t.Run(kind, func(t *testing.T) {
			f := censusFixture(t)
			dir := filepath.Join(f.project, ".weft/plugins", "owned")
			censusWrite(t, filepath.Join(dir, "plugin.yaml"), censusManifest("owned", "bin/owned"))
			t.Setenv("CENSUS_ENUM_TARGET", dir)
			t.Setenv("CENSUS_ENUM_KIND", kind)
			names, err := censusDiskNames(t.Context(), filepath.Dir(dir), SourceProject)
			if os.Getenv("CENSUS_ENUM_FAULTS") == "1" {
				if err == nil || len(names) != 0 {
					t.Fatal("vanished enumerated source accepted", names, err)
				}
				if _, statErr := os.Stat(filepath.Join(dir, "plugin.yaml")); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatal("enumerated fault not reached", statErr)
				}
			} else if err != nil || !slices.Contains(names, "owned") {
				t.Fatal("healthy enumerated source failed", names, err)
			}
		})
	}
}

func TestProjectCensusPrerequisiteQualifications(t *testing.T) {
	root, e := os.Stat(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	other, e := os.Stat(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, caller := range []string{"unreadable-root", "parent-unreadable"} {
		t.Run(caller, func(t *testing.T) {
			for _, proof := range []error{os.ErrPermission, nil, os.ErrNotExist} {
				spy := &censusPrerequisiteSpy{}
				entered := censusPermissionProceed(spy, proof)
				if errors.Is(proof, os.ErrPermission) {
					if !entered || spy.failed || spy.skipped != "" {
						t.Fatal("available EACCES qualification skipped")
					}
				} else if proof == nil {
					if entered || spy.failed || spy.skipped != "census EACCES: denied traversal prerequisite unavailable" {
						t.Fatal("EACCES prerequisite did not skip")
					}
				} else if entered || !spy.failed || spy.skipped != "" {
					t.Fatal("unexpected EACCES setup error skipped")
				}
			}
		})
	}
	for _, tc := range []struct {
		info os.FileInfo
		err  error
		want int
	}{{root, nil, 1}, {other, nil, 0}, {nil, os.ErrNotExist, 0}, {nil, os.ErrPermission, -1}} {
		spy := &censusPrerequisiteSpy{}
		entered := censusCaseProceed(spy, root, tc.info, nil, tc.err)
		if tc.want == 1 && (!entered || spy.failed || spy.skipped != "") {
			t.Fatal("available case-location qualification skipped")
		}
		if tc.want == 0 && (entered || spy.failed || spy.skipped != "census case-location: insensitive filesystem prerequisite unavailable") {
			t.Fatal("case-location prerequisite did not skip")
		}
		if tc.want < 0 && (entered || !spy.failed || spy.skipped != "") {
			t.Fatal("unexpected case-location setup error skipped")
		}
	}
}

type censusPrerequisiteActions interface {
	Skip(...any)
	Fatal(...any)
}
type censusPrerequisiteSpy struct {
	skipped string
	failed  bool
}

func (s *censusPrerequisiteSpy) Skip(args ...any) { s.skipped = fmt.Sprint(args...) }
func (s *censusPrerequisiteSpy) Fatal(...any)     { s.failed = true }
func censusPermissionProceed(t censusPrerequisiteActions, proof error) bool {
	if proof == nil {
		t.Skip("census EACCES: denied traversal prerequisite unavailable")
		return false
	}
	if !errors.Is(proof, os.ErrPermission) {
		t.Fatal(proof)
		return false
	}
	return true
}
func censusCaseProceed(t censusPrerequisiteActions, root, variant os.FileInfo, rootErr, variantErr error) bool {
	if rootErr != nil {
		t.Fatal(rootErr)
		return false
	}
	if root == nil || !root.IsDir() {
		t.Fatal("invalid case fixture root")
		return false
	}
	if errors.Is(variantErr, os.ErrNotExist) {
		t.Skip("census case-location: insensitive filesystem prerequisite unavailable")
		return false
	}
	if variantErr != nil {
		t.Fatal(variantErr)
		return false
	}
	if variant == nil || !variant.IsDir() {
		t.Fatal("invalid case fixture variant")
		return false
	}
	if !os.SameFile(root, variant) {
		t.Skip("census case-location: insensitive filesystem prerequisite unavailable")
		return false
	}
	return true
}

func TestProjectCensusPrerequisiteBindings(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("qualification source unavailable")
	}
	file, err := parser.ParseFile(token.NewFileSet(), here, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ fn, call string }{
		{"TestProjectCensusUnreadableDiscoveryRoot", "censusPermissionProceed(t, proof)"},
		{"TestProjectCensusDiscoveryRootShapeAndRaces", "censusPermissionProceed(t, err)"},
		{"TestProjectCensusLocationCase", "censusCaseProceed(t, a, b, nil, err)"},
	} {
		found := false
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != tc.fn {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					var b bytes.Buffer
					if e := format.Node(&b, token.NewFileSet(), call); e != nil {
						t.Fatal(e)
					}
					if b.String() == tc.call {
						found = true
					}
				}
				return true
			})
		}
		if !found {
			t.Fatal("plugin qualification binding lost", tc.fn)
		}
	}
}
