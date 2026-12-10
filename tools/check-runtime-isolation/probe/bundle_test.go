//go:build darwin || linux

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestBundleReferenceReadOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var output bytes.Buffer
	if err := bundleOperation("bundle-reference", strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	var reference struct {
		ProtocolVersion int               `json:"protocol_version"`
		Available       bool              `json:"available"`
		SourceChecksums map[string]string `json:"source_checksums"`
	}
	if err := json.Unmarshal(output.Bytes(), &reference); err != nil || reference.ProtocolVersion != 1 || len(reference.SourceChecksums) == 0 {
		t.Fatalf("invalid read-only reference: %s %v", output.String(), err)
	}
}

func TestBundleManifestChecksumBinding(t *testing.T) {
	manifest := "name: weft-local\nversion: 0.1.0\ntransport: stdio\nbinary: bin/weft-local\nbundle: {}\n"
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(manifest)))
	for _, scenario := range []string{"matching", "different", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			checksums := map[string]string{"staged/weft-local/bin/weft-local": strings.Repeat("a", 64)}
			if scenario != "missing" {
				checksums["staged/weft-local/plugin.yaml"] = checksum
			}
			if scenario == "different" {
				checksums["staged/weft-local/plugin.yaml"] = strings.Repeat("b", 64)
			}
			request, err := json.Marshal(bundleChecksums{Checksums: checksums, Manifest: manifest})
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if err := bundleOperation("bundle-checksums", bytes.NewReader(request), &output); err != nil {
				t.Fatal(err)
			}
			var result bundleValidation
			if err := json.Unmarshal(output.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if scenario == "matching" {
				if !result.Valid || result.Reason != "" {
					t.Fatalf("matching manifest refused: %+v", result)
				}
			} else if result.Valid || result.Reason != "manifest-mismatch" {
				t.Fatalf("unbound manifest accepted: %+v", result)
			}
		})
	}
}

func TestBundleProtocolAndValidationRefusals(t *testing.T) {
	for _, input := range []string{`{"checksums":{},"unknown":true}`, `{"checksums":{},"checksums":{}}`, `[]`, `{`} {
		if err := bundleOperation("bundle-checksums", strings.NewReader(input), &bytes.Buffer{}); err == nil {
			t.Fatalf("invalid protocol accepted: %s", input)
		}
	}
	if result := validateBundleChecksums(bundleChecksums{}); result.Valid || result.Reason != "manifest-mismatch" {
		t.Fatalf("empty marker accepted: %+v", result)
	}
	if result := validateBundleChecksums(bundleChecksums{
		Checksums: map[string]string{"staged/weft-local/plugin.yaml": strings.Repeat("a", 64)},
		Manifest:  "name: other\nversion: 0.1.0\ntransport: stdio\nbinary: bin/weft-local\n",
	}); result.Valid || result.Reason != "manifest-mismatch" {
		t.Fatalf("wrong manifest accepted: %+v", result)
	}
}
