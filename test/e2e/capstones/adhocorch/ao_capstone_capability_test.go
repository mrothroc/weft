//go:build darwin || linux

package adhocorch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/bundledprereq"
)

// The daemon owner's artifact-hook capability, as declared in the bundled
// weft-local manifest (components.daemon.capabilities) and required by
// internal/daemon/runcomposition.artifactDeclaration. The fixture removes this
// declaration from a project-local copy of the plugin, which is the only way an
// e2e fixture can run without the capability: the declaration is manifest data,
// so no product surface can disable it at run time.
const aoArtifactHookCapability = "execution:artifact-hooks-v1"

// aoInstallHooklessPlugin projects the bundled weft-local payload into a
// PROJECT-LOCAL plugin directory (`.weft/plugins/weft-local`, which outranks the
// bundled copy) and deletes exactly one capability declaration from its copied
// manifest. The binary, workflows, schemas and skills are copied verbatim, so
// the daemon owner behaves identically apart from the missing capability — the
// component that would publish stage artifacts simply does not advertise it.
//
// Ordering matters: the bundled payload is materialized into the fixture cache
// with one real CLI call BEFORE the shadow exists, so that call reads the
// bundled plugin rather than the copy this helper is about to create.
func aoInstallHooklessPlugin(t *testing.T, f *aoFixture) {
	t.Helper()
	f.run(t, "plugin", "list", "-o", "json")
	src := aoMaterializedPluginDir(t, f)

	shadow := filepath.Join(f.root, ".weft", "plugins", "weft-local")
	if err := os.MkdirAll(shadow, 0700); err != nil {
		t.Fatalf("mkdir hookless plugin: %v", err)
	}
	aoCopyPluginPayload(t, src, shadow)
	aoDropArtifactHookCapability(t, filepath.Join(shadow, "plugin.yaml"))
}

// aoMaterializedPluginDir finds the versioned bundled weft-local directory in the
// fixture's private plugin cache.
func aoMaterializedPluginDir(t *testing.T, f *aoFixture) string {
	t.Helper()
	return filepath.Dir(bundledprereq.RequireMaterializedArtifact(t, f.cache, "plugin.yaml"))
}

// aoCopyPluginPayload copies a plugin directory recursively, preserving the
// executable bit the plugin binary needs.
func aoCopyPluginPayload(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read plugin payload %s: %v", src, err)
	}
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("stat %s: %v", from, err)
		}
		if entry.IsDir() {
			if err := os.MkdirAll(to, 0700); err != nil {
				t.Fatalf("mkdir %s: %v", to, err)
			}
			aoCopyPluginPayload(t, from, to)
			continue
		}
		body, err := os.ReadFile(from) // #nosec G304 -- fixture-owned plugin payload.
		if err != nil {
			t.Fatalf("read %s: %v", from, err)
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0600
		}
		aoWrite(t, to, string(body), mode)
	}
}

// aoDropArtifactHookCapability removes the artifact-hook capability entry — its
// `- name:` line and the keys indented beneath it — from a copied manifest,
// leaving every other declaration untouched. A manifest that does not declare it
// exactly once is a fixture failure, never a silent no-op: without the removal
// the arm would prove nothing.
func aoDropArtifactHookCapability(t *testing.T, manifest string) {
	t.Helper()
	lines := strings.Split(aoReadFile(t, manifest), "\n")
	entry := "- name: " + aoArtifactHookCapability
	found := -1
	for i, line := range lines {
		if strings.TrimSpace(line) != entry {
			continue
		}
		if found >= 0 {
			t.Fatalf("%s declares %s more than once", manifest, aoArtifactHookCapability)
		}
		found = i
	}
	if found < 0 {
		t.Fatalf("%s does not declare %s; the fixture cannot withhold it", manifest, aoArtifactHookCapability)
	}
	indent := len(lines[found]) - len(strings.TrimLeft(lines[found], " "))
	end := found + 1
	for end < len(lines) {
		next := lines[end]
		if strings.TrimSpace(next) == "" {
			break
		}
		if len(next)-len(strings.TrimLeft(next, " ")) <= indent {
			break
		}
		end++
	}
	dropped := lines[found:end]
	if len(dropped) < 2 {
		t.Fatalf("%s: capability entry has no keys beneath it: %v", manifest, dropped)
	}
	out := append(append([]string{}, lines[:found]...), lines[end:]...)
	aoWrite(t, manifest, strings.Join(out, "\n"), 0600)
}

// aoAssertProjectPlugin asserts the project-local copy is the plugin the host
// actually selected — one provider per component, and it is the project copy —
// so a run that completes did so without the capability rather than against the
// bundled declaration the fixture still carries underneath it.
func aoAssertProjectPlugin(t *testing.T, f *aoFixture) {
	t.Helper()
	var providers []struct {
		Source     string   `json:"source"`
		Components []string `json:"components"`
	}
	body := f.run(t, "plugin", "list", "-o", "json")
	if err := json.Unmarshal([]byte(body), &providers); err != nil {
		t.Fatalf("decode plugin list: %v; payload prefix=%q", err, aoExcerpt(body))
	}
	sources := map[string][]string{}
	for _, provider := range providers {
		for _, component := range provider.Components {
			sources[component] = append(sources[component], provider.Source)
		}
	}
	for _, component := range []string{"daemon", "storage", "gates", "patterns"} {
		switch owners := sources[component]; {
		case len(owners) != 1:
			t.Fatalf("%s has %d providers %v, want exactly the project copy: %s", component, len(owners), owners, aoExcerpt(body))
		case owners[0] != "project":
			t.Errorf("%s owner source=%q want project (the hookless copy): %s", component, owners[0], aoExcerpt(body))
		}
	}
}
