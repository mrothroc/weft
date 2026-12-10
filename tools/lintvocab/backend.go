package lintvocab

import "regexp"

// BackendVocab is the single source of truth for the cloud-backend
// vocabulary that weft's neutrality guards forbid. weft is a
// domain-neutral runner (and, for OSS publication, a domain-neutral set
// of public docs): neither the core Go tree nor the committed docs/specs
// may name a specific closed-source cloud backend / product.
//
// Two guards consume this list so the vocabulary is declared in exactly
// one place:
//
//   - tools/lint-core-vocab scans every .go file under core/ (comments,
//     strings, identifiers).
//   - tools/lint-docs-vocab scans committed Markdown under docs/ + specs/
//     (excluding accepted-historical paths).
//
// Adding, removing, or retuning a token here updates both guards at once.
//
// # Token set and precision (verbatim from the original core-vocab guard)
//
// Matching catches both prose (comments/strings) AND the CamelCase-leading
// identifier form of each token, because a backend name can re-leak as an
// identifier (C2StatusEndpoint, GCSBucket, FirestoreStore), not only as
// prose:
//
//   - Ambiguous acronyms (C2, GCS, GCP) are matched CASE-SENSITIVELY as
//     `\b<TOK>(?:[A-Z0-9]|\b)`: the leading word boundary + uppercase form
//     fires on a standalone acronym AND on a CamelCase identifier that
//     STARTS with it (C2Status, GCSBucket, GCPProject), while the case
//     sensitivity + boundary rule keep it off lowercase identifiers, hex
//     bytes, and underscore constants. A lowercase continuation (GCStats —
//     GC statistics) does NOT fire, which is exactly the desired split from
//     GCSBucket. This is also what lets accurate LOWERCASE code-symbol
//     references (a `worker:c2` capability, a `pkg/c2/...` path) remain in a
//     neutralized doc without tripping the guard.
//   - Distinctive product names (c2client, Cloud Run, Firestore, Firebase,
//     BigQuery, gcloud, Google Cloud) are matched case-insensitively with a LEADING
//     boundary and no trailing boundary, so identifier suffixes fire too
//     (FirestoreStore, BigQuerySink, gcloudClient).
//
// Deliberately NOT matched (each a verified false-positive source): the
// spelled-out phrase "command-and-control" (a security term, not the
// backend), the bare word "cloud", and googleapis / storage.googleapis.com
// (neutral egress/tarball URLs). See tools/lint-core-vocab/main.go for the
// full rationale these regexes were introduced with.

// AllowToken suppresses a finding on the same source line in either guard.
// Use only for a genuinely load-bearing exception (reword the text or move
// the backend reference out instead).
const AllowToken = "weft:allow-core-vocab"

// Term is one forbidden vocabulary token (a backend name or an SDLC-domain word):
// a human-readable name, the compiled regex that detects it, and a short rationale
// surfaced in guard diagnostics.
type Term struct {
	Name string
	Re   *regexp.Regexp
	Why  string
}

// backendTerms is the authoritative cloud/C2/Cloud-Run vocabulary set that
// weft core AND weft public docs must not name. Case-sensitivity is
// per-token: ambiguous acronyms are uppercase-only + word-bounded so they
// cannot fire on lowercase identifiers / hex / underscore constants;
// unambiguous product names are case-insensitive. When a token legitimately
// needs to change, edit exactly one line here and both guards follow.
var backendTerms = []Term{
	// The weft command-and-control cloud backend. Case-sensitive uppercase,
	// with a leading word boundary and an uppercase/digit-or-boundary
	// continuation: fires on standalone "C2" and CamelCase "C2StatusEndpoint",
	// but NOT on spelled-out "command-and-control", lowercase "c2", "0xC2"
	// (no boundary between x and C), or "MAX_C2" ('_' is a word char).
	{Name: "C2", Re: regexp.MustCompile(`\bC2(?:[A-Z0-9]|\b)`), Why: "the command-and-control cloud backend"},
	// The generated C2 client package. Leading boundary, no trailing boundary.
	{Name: "c2client", Re: regexp.MustCompile(`(?i)\bc2client`), Why: "the generated C2 client package"},
	// GCP serverless product. Mandatory space/hyphen separator matches
	// "Cloud Run" / "Cloud-Run" prose but not the ambiguous "CloudRunner".
	{Name: "Cloud Run", Re: regexp.MustCompile(`(?i)\bcloud[ -]run`), Why: "the Cloud Run serverless product"},
	// Google Cloud Storage. Case-sensitive uppercase; fires on "GCS" and
	// "GCSBucket" but NOT on "GCStats" (lowercase continuation).
	{Name: "GCS", Re: regexp.MustCompile(`\bGCS(?:[A-Z0-9]|\b)`), Why: "Google Cloud Storage"},
	// GCP document database. Leading boundary, no trailing boundary.
	{Name: "Firestore", Re: regexp.MustCompile(`(?i)\bfirestore`), Why: "the Firestore document database"},
	// GCP identity/auth product. Leading boundary, no trailing boundary so
	// FirebaseAuth / firebaseClient suffixes fire too. Docs must name the
	// neutral role ("the cloud identity provider") not the product.
	{Name: "Firebase", Re: regexp.MustCompile(`(?i)\bfirebase`), Why: "the Firebase identity/auth product"},
	// GCP analytics database. Leading boundary, no trailing boundary.
	{Name: "BigQuery", Re: regexp.MustCompile(`(?i)\bbigquery`), Why: "the BigQuery analytics database"},
	// GCP CLI. Leading boundary, no trailing boundary.
	{Name: "gcloud", Re: regexp.MustCompile(`(?i)\bgcloud`), Why: "the gcloud CLI"},
	// Google Cloud Platform acronym. Case-sensitive uppercase.
	{Name: "GCP", Re: regexp.MustCompile(`\bGCP(?:[A-Z0-9]|\b)`), Why: "Google Cloud Platform"},
	// The provider named in prose or as a CamelCase identifier. Optional space
	// so "Google Cloud" and "GoogleCloud" both fire.
	{Name: "Google Cloud", Re: regexp.MustCompile(`(?i)\bgoogle ?cloud`), Why: "the Google Cloud provider"},
}

// BackendTerms returns the shared forbidden cloud-backend vocabulary. The
// slice is freshly built per call (callers may sort/iterate freely); the
// compiled regex pointers are shared and safe for concurrent use.
func BackendTerms() []Term {
	out := make([]Term, len(backendTerms))
	copy(out, backendTerms)
	return out
}
