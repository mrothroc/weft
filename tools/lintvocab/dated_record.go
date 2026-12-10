package lintvocab

import "path"

// DatedRecordPattern is one family of dated, point-in-time records: documents
// that describe what was true when they were written. Rewriting them to current
// vocabulary would misrepresent the record, so document guards may exempt them.
type DatedRecordPattern struct {
	Pattern string // path.Match pattern over a repo-relative, slash-separated path
	Reason  string
}

// datedRecordPatterns is the single definition of the dated-record class.
// lint-docs-vocab's accepted paths must belong to it. lint-oss-product-refs no
// longer exempts it: for publication, dated records are redacted in place with
// a publication note. Keep it short: every entry exempts documents from each
// guard that uses it.
var datedRecordPatterns = []DatedRecordPattern{
	{"docs/adr/*.md", "architecture decision records are dated historical records"},
	{"docs/audits/*.md", "audit artifacts record evidence as of their audited base"},
	{"docs/specs/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]-*.md", "dated design-history spec"},
	{"docs/superpowers/specs/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]-*.md", "dated design-history spec"},
}

// DatedRecordPatterns returns a copy of the dated-record class.
func DatedRecordPatterns() []DatedRecordPattern {
	return append([]DatedRecordPattern(nil), datedRecordPatterns...)
}

// DatedRecordReason reports whether rel (repo-relative, slash-separated) is a
// dated record, and why.
func DatedRecordReason(rel string) (string, bool) {
	for _, p := range datedRecordPatterns {
		if ok, _ := path.Match(p.Pattern, rel); ok {
			return p.Reason, true
		}
	}
	return "", false
}
