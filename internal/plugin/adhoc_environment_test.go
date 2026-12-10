package plugin

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocReferenceBootstrapIsHostOwned(t *testing.T) {
	discovered := []DiscoveredPlugin{{Env: map[string]string{daemonproto.AdhocReferenceBootstrapEnv: "ambient-forged-key"}}}
	AttachAdhocReferenceEnvironment(discovered)
	if discovered[0].Env[daemonproto.AdhocReferenceBootstrapEnv] != "" {
		t.Fatal("ambient issuer bootstrap survived trusted attachment")
	}
	for _, mode := range []PluginEnvMode{EnvModeEnforce, EnvModeObserve} {
		t.Run(mode.String(), func(t *testing.T) {
			t.Setenv(daemonproto.AdhocReferenceBootstrapEnv, "ambient-forged-key")
			out := filepath.Join(t.TempDir(), "child-env")
			transport := NewStdioTransportWithMode(writeEnvDumpScript(t, out), "fixture", mode)
			transport.SetEnv(daemonproto.AdhocReferenceBootstrapEnv, discovered[0].Env[daemonproto.AdhocReferenceBootstrapEnv])
			if got := readChildEnvKeys(t, transport, out)[daemonproto.AdhocReferenceBootstrapEnv]; got != "" {
				t.Fatal("ambient bootstrap reached actual child in", mode.String())
			}
		})
	}
}

func TestAdhocReferenceLaunchTrustRequiresNoAuthorityIO(t *testing.T) {
	// Neither the invalid project nor the deliberately unusable authority locator
	// is needed for generic plugin boot. No executable is started here.
	t.Setenv(runtimepath.AuthorityEnv, "relative-unusable-root")
	home := t.TempDir()
	t.Setenv("HOME", home)
	var previous string
	var previousPublic []byte
	for range 2 {
		pm := NewPluginManager()
		owner := reconcileTestPlugin("provider", SourceProject, map[string]*Component{"daemon": {Enabled: true}})
		owner.Transport = NewStdioTransportWithMode("/does/not/exist", "fixture", EnvModeEnforce)
		pm.plugins["provider"] = owner
		if err := ApplyAdhocReferenceEnvironment(t.Context(), pm, "/does/not/exist"); err != nil {
			t.Fatal("generic boot accessed authority:", err)
		}
		raw := owner.Discovered.Env[daemonproto.AdhocReferenceBootstrapEnv]
		launch, err := daemonproto.DecodeAdhocLaunchBootstrap([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if launch.HostIncarnation == previous {
			t.Fatal("launch trust reused across hosts")
		}
		previous = launch.HostIncarnation
		if bytes.Equal(previousPublic, launch.PublicKey) {
			t.Fatal("launch signing key reused across hosts")
		}
		previousPublic = launch.PublicKey
		if !launch.PublicKey.Equal(owner.adhocLaunch.key.Public().(ed25519.PublicKey)) {
			t.Fatal("launch public root does not match host signing key")
		}
		for _, material := range [][]byte{owner.adhocLaunch.key, owner.adhocLaunch.key.Seed()} {
			for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawURLEncoding} {
				if strings.Contains(raw, encoding.EncodeToString(material)) {
					t.Fatal("encoded launch private material escaped")
				}
			}
		}

		if bytes.Contains([]byte(raw), owner.adhocLaunch.key) {
			t.Fatal("launch private key escaped")
		}
		if err := ApplyAdhocReferenceEnvironment(t.Context(), pm, "/another/unusable/path"); err != nil {
			t.Fatal(err)
		}
		if raw != owner.Discovered.Env[daemonproto.AdhocReferenceBootstrapEnv] {
			t.Fatal("launch trust replaced within same owner session")
		}
		entries, err := os.ReadDir(home)
		if err != nil || len(entries) != 0 {
			t.Fatalf("memory-only launch setup persisted state: entries=%d %v", len(entries), err)
		}

	}
}
