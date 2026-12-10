package codereview

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// TestCrossRepoBytePinning pins the EXACT byte output and source_sha for
// each of the canonical wireshape profiles WEFT actively uses. These
// literals MUST match byte-for-byte against the corresponding cases in
// the cloud-side pkg/review/wireshape/sha_equivalence_test.go fixture.
//
// An earlier alignment change removed the legacy shape3 ("cli_files_map_only")
// from this fixture along with MarshalFilesMap itself — the CLI
// source_sha helper now routes through MarshalInline so the producer
// (toWireArtifact) and the comparator (computeExpectedCodeReviewSHA)
// fingerprint identical bytes. The cloud-side pin for that shape
// survives unilaterally (dead-code-with-its-own-tests) until a paired
// cleanup task drops the cloud mirror; the asymmetry is deliberate and
// scoped to a future cleanup.
//
// Drift in either side for the REMAINING shapes surfaces here on next
// build. The whole point of that alignment work is that these literals
// do not depend on which side you read them from. If you update one of
// these, you MUST also update the matching wantBytes / wantSourceS
// literal in the cloud-side test.
func TestCrossRepoBytePinning(t *testing.T) {
	cases := []struct {
		name        string
		build       func() ([]byte, error)
		wantBytes   string
		wantSourceS string // hex SHA256 over wantBytes
	}{
		{
			name: "shape1_single_inline",
			build: func() ([]byte, error) {
				return MarshalInline(
					map[string]string{"foo.go": "package foo\n"},
					"foo.go",
					"", "", "",
				)
			},
			wantBytes:   `{"file_content":"package foo\n","file_path":"foo.go"}`,
			wantSourceS: "3ca8c875012c12049ab9aeab98f8a196d0c3d1663742c70b3e7ee029d7c4fa64",
		},
		{
			name: "shape2_multi_inline_with_context",
			build: func() ([]byte, error) {
				return MarshalInline(
					map[string]string{
						"a.go": "package a\n",
						"b.go": "package b\n",
					},
					"a.go",
					"refactored A and B",
					"proj-42",
					"rel-99",
				)
			},
			wantBytes:   `{"context":"refactored A and B","file_content":"package a\n","file_path":"a.go","files":{"a.go":"package a\n","b.go":"package b\n"},"project_id":"proj-42","release_id":"rel-99"}`,
			wantSourceS: "f492e4947466ec410eb4a6f78db9469bce041487424574393e84cb66db410315",
		},
		{
			name: "shape4_worker_slim",
			build: func() ([]byte, error) {
				return MarshalSlim(
					[]string{"a.go", "b.go", "c.go"},
					"diff", "HEAD", "test ctx",
				)
			},
			wantBytes:   `{"base_ref":"HEAD","context":"test ctx","scope":"diff","submitted_files":["a.go","b.go","c.go"]}`,
			wantSourceS: "43f5b96c69b95dc0d58d8de1f6b79438e27abaebd5b5293a36f5ea096b4bf1f9",
		},
		{
			name: "shape5_relative_paths_and_whitespace_edge_cases",
			build: func() ([]byte, error) {
				return MarshalSlim(
					[]string{"./b.go", "a.go", "b.go", "  c.go ", "."},
					"", "", "",
				)
			},
			wantBytes:   `{"submitted_files":["a.go","b.go","c.go"]}`,
			wantSourceS: "07068175536d51aa996025729662df42c321fa9ef773d9c2c11ae458fdcf2f41",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.build()
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if string(got) != tc.wantBytes {
				t.Fatalf("wire bytes drift (cross-repo divergence):\n got: %s\nwant: %s\n\nIf you intentionally changed the wire shape, you MUST also update the cloud-side pkg/review/wireshape/sha_equivalence_test.go fixtures in lockstep.", string(got), tc.wantBytes)
			}
			// Pin source_sha against the LITERAL hex value so a
			// regression in computeSourceSHA / sha256Hex itself
			// surfaces here, not just byte drift. Before this
			// strengthening, the test compared sha256Hex(got) to
			// sha256Hex(wantBytes) which was tautological once the
			// bytes assertion passed.
			gotSHA := sha256Hex(string(got))
			if gotSHA != tc.wantSourceS {
				t.Fatalf("source_sha drift: got %s want %s (over bytes %q)", gotSHA, tc.wantSourceS, string(got))
			}
		})
	}
}

// TestRejectsBadInput pins the error semantics.
func TestRejectsBadInput(t *testing.T) {
	if _, err := MarshalInline(nil, "", "", "", ""); err == nil {
		t.Errorf("MarshalInline(nil) returned no error")
	}
	if _, err := MarshalInline(map[string]string{}, "", "", "", ""); err == nil {
		t.Errorf("MarshalInline({}) returned no error")
	}
	if _, err := MarshalInline(map[string]string{"a.go": "x"}, "missing.go", "", "", ""); err == nil {
		t.Errorf("MarshalInline with bogus primary returned no error")
	}
}

// (TestMarshalFilesMap_EmptyInput was deleted in an earlier cleanup
// along with MarshalFilesMap itself. The CLI's "no-fingerprint on
// empty files" contract is preserved at the
// computeExpectedCodeReviewSHA layer and pinned by
// TestComputeExpectedCodeReviewSHA_InlineDeterministic in
// internal/cli/source_sha_test.go.)

// TestMarshalSlim_AllEmpty_YieldsEmptyObject — never return nil bytes;
// the cloud handler always sees a populated project_data field.
func TestMarshalSlim_AllEmpty_YieldsEmptyObject(t *testing.T) {
	got, err := MarshalSlim(nil, "", "", "")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if string(got) != `{}` {
		t.Fatalf("got %q, want '{}'", got)
	}
}

// TestDecodesIntoGeneratedShape proves the bytes we produce parse cleanly
// through a strict decoder that mirrors the cloud-side generated type's
// fields. Catches a future field drift where someone adds a builder field
// that the cloud spec doesn't have (which would round-trip through the
// cloud's lenient decoder but break the byte contract).
func TestDecodesIntoGeneratedShape(t *testing.T) {
	got, err := MarshalInline(
		map[string]string{"foo.go": "package foo\n"},
		"foo.go", "a context", "proj", "rel",
	)
	if err != nil {
		t.Fatalf("MarshalInline: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(got))
	dec.DisallowUnknownFields()
	// This strict mirror MUST stay in lockstep with the cloud-side
	// generated reviewapigen.CodeReviewProjectData.
	type strict struct {
		BaseRef        *string            `json:"base_ref,omitempty"`
		Context        *string            `json:"context,omitempty"`
		Diff           *string            `json:"diff,omitempty"`
		Encoding       *string            `json:"encoding,omitempty"`
		FileContent    *string            `json:"file_content,omitempty"`
		FilePath       *string            `json:"file_path,omitempty"`
		Files          *map[string]string `json:"files,omitempty"`
		Language       *string            `json:"language,omitempty"`
		ProjectId      *string            `json:"project_id,omitempty"`
		ReleaseId      *string            `json:"release_id,omitempty"`
		Scope          *string            `json:"scope,omitempty"`
		SubmittedFiles *[]string          `json:"submitted_files,omitempty"`
	}
	var s strict
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("strict decode: %v\nbytes: %s", err, string(got))
	}
}

// sha256Hex independently computes the hex SHA256 of s — used by the
// pinned-bytes test above so the test fails on any drift between the
// wire bytes and the matching hex SHA literal.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
