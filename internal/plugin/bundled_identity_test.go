package plugin

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBundledIdentityMatchesMaterializer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	name, manifest, inventory := bundledPluginFixture(t)
	reference, err := BundledPayloadReference(name)
	if err != nil || !reference.Available {
		t.Fatalf("real staged reference required: %+v %v", reference, err)
	}
	full, short := requireBundledPayloadDigest(t, name, manifest, inventory)
	if reference.ContentDigest != full {
		t.Fatal("reference differs from materializer payload digest")
	}
	if _, err := materializeOne(nil, name, manifest, inventory); err != nil {
		t.Fatal(err)
	}
	entry := pluginContentVersionDir(root, manifest.Name, manifest.Version, short)
	marker, err := readMarker(entry)
	if err != nil || marker == nil || marker.ContentDigest != full || !reflect.DeepEqual(marker.Checksums, reference.Checksums) {
		t.Fatalf("reference/marker disagreement: %+v %v", marker, err)
	}
	digest, err := BundledChecksumDigest(name, marker.Checksums)
	if err != nil || digest != full {
		t.Fatalf("marker reduction differs: %s %v", digest, err)
	}
	actual, err := fileSHA256(filepath.Join(entry, "bin", "weft-local"))
	if err != nil || actual != reference.BinarySHA256 {
		t.Fatal("reference runtime checksum is not the actual executable checksum", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatal("identity/materialization unexpectedly used HOME", err)
	}
}

func TestBundledIdentityRejectsInvalidChecksums(t *testing.T) {
	sha := strings.Repeat("a", 64)
	for _, key := range []string{"staged/other/bin/x", "staged/weft-local/../x", "staged/weft-local/a//b",
		"staged/weft-local/a/./b", "staged/weft-local/a\\b", "staged/weft-local/.weft-materialized.json"} {
		t.Run(key, func(t *testing.T) {
			if _, err := BundledChecksumDigest("weft-local", map[string]string{key: sha}); err == nil {
				t.Fatal("invalid marker coordinate accepted")
			}
		})
	}
	for _, value := range []string{"", "a", strings.Repeat("A", 64), strings.Repeat("z", 64)} {
		if _, err := BundledChecksumDigest("weft-local", map[string]string{"staged/weft-local/plugin.yaml": value}); err == nil {
			t.Fatal("invalid SHA accepted")
		}
	}
	if _, err := BundledChecksumDigest("weft-local", nil); err == nil {
		t.Fatal("empty marker accepted")
	}
}
