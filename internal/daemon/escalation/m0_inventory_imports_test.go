package escalation_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func inventoryFixture(t *testing.T, source string) []m0SourceDefinition {
	t.Helper()
	defs, err := deriveM0SourceInventory(t, []m0SourceInput{{Path: "fixture/source.go", Data: []byte("package fixture\n" + source)}})
	if err != nil {
		t.Fatal(err)
	}
	return defs
}

func fixtureExclusion(d m0SourceDefinition) m0SourceDisposition {
	return m0SourceDisposition{Path: d.Path, Symbol: d.Symbol, Platform: d.Platform,
		Digest: d.Digest, BodyDigest: d.BodyDigest, ExclusionReason: "reviewed fixture"}
}

func inventoryBytes(t *testing.T, rows []m0SourceDisposition) []byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "m0-source-reviewed.json")
	if err := writeM0Reviewed(file, rows); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestM0InventoryUnrelatedEditLeavesEntriesUnchanged(t *testing.T) {
	// A local selector catches a fallback that treats every unknown X.Sel
	// as a possible use of an unrelated third-party import.
	const source = `type item struct{ value int }
func read(i item) int { return i.value }
func zero() int { return 0 }
`
	before := inventoryFixture(t, source)
	if len(before) != 3 {
		t.Fatalf("want three baseline declarations, got %d", len(before))
	}
	var reviewed []m0SourceDisposition
	for _, d := range before {
		reviewed = append(reviewed, fixtureExclusion(d))
	}
	saved := inventoryBytes(t, reviewed)
	for _, tc := range []struct{ name, imports, expr string }{
		{"function", "", "1"},
		{"stdlib", "import \"strings\"\n", `strings.TrimSpace(" x ")`},
		{"third-party", "import \"gopkg.in/yaml.v3\"\n", "yaml.Node{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helper := "func extra() any { return " + tc.expr + " }\n"
			actual := inventoryFixture(t, tc.imports+source+helper)
			if len(actual) != len(before)+1 || actual[0].Symbol != "extra" {
				t.Fatalf("missing helper: %v", actual)
			}
			if tc.imports != "" && actual[0].Digest == inventoryFixture(t, helper)[0].Digest {
				t.Fatal("helper lost its own import")
			}
			if !slices.Equal(actual[1:], before) {
				t.Error("unrelated helper changed existing definitions")
			}
			out, err := refreshM0SourceCoverage(actual, reviewed, false)
			if out != nil || err == nil || !strings.Contains(err.Error(), "NEW unregistered migration-source creator: fixture/source.go:extra") {
				t.Fatalf("expected refusal of unreviewed helper, got %v", err)
			}
			// Grant only the new disposition. Compare the old rows after the
			// same refresh and serialization as the Make target.
			out, err = refreshM0SourceCoverage(actual, append(slices.Clone(reviewed), fixtureExclusion(actual[0])), false)
			if err != nil {
				t.Fatal(err)
			}
			if len(out) != len(actual) || !bytes.Equal(saved, inventoryBytes(t, out[:len(before)])) {
				t.Fatal("refresh rewrote existing reviewed rows")
			}
		})
	}
}

func TestM0InventoryRelevantImportEditChangesEntry(t *testing.T) {
	fixture := func(imp, qualifier string) []m0SourceDefinition {
		return inventoryFixture(t, "import "+imp+"\nfunc base() string { return "+qualifier+".Base(\"a/b\") }\nfunc other() {}\n")
	}
	for _, tc := range []struct{ name, from, to, qualifier, diagnostic string }{
		{"path", `path "path"`, `path "path/filepath"`, "path", "IMPORT-ONLY digest change"},
		{"explicit alias", `"path"`, `path "path"`, "path", "IMPORT-ONLY digest change"},
		{"rename", `"path"`, `p "path"`, "p", "BODY changed migration-source definition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after := fixture(tc.from, "path"), fixture(tc.to, tc.qualifier)
			reviewed := []m0SourceDisposition{fixtureExclusion(before[0]), fixtureExclusion(before[1])}
			bodyEdit := tc.qualifier != "path"
			if before[0].Digest == after[0].Digest || (before[0].BodyDigest != after[0].BodyDigest) != bodyEdit {
				t.Fatalf("wrong digest change for base: %v -> %v", before[0], after[0])
			}
			want := tc.diagnostic + ": fixture/source.go:base"
			if err := compareM0SourceCoverage(after, reviewed); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected %q, got %v", want, err)
			}
			if before[1] != after[1] {
				t.Error("import edit also changed unrelated sibling other")
			}
			out, err := refreshM0SourceCoverage(after, reviewed, bodyEdit)
			if err != nil {
				t.Fatal(err)
			}
			if err := compareM0SourceCoverage(after, out); err != nil {
				t.Fatal(err)
			}
		})
	}
}
