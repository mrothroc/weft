package redaction

import (
	"bytes"
	"strings"
)

// Stream sanitizes record payloads before their delimiters or decoration exist.
// It is owned by one serialized producer. Exact literal carry is bounded by the
// longest literal. Shared fragment carry is bounded by MinEnvValueLen-1.
// Optional policy context is bounded by PolicyWindow and a PEM candidate.
// Already safe text may wait for the rest of its original record.
type Stream struct {
	workspace     []int64
	mode          Mode
	fragmentScan  int
	policy        *PatternPolicy
	policyRecords bool
	policyLines   bool
	matcher       *Matcher
	raw           []byte
	insideToken   bool
	masked        []bool
	records       []record
	paths         diagnosticPaths
	maskPaths     bool
	pathOpen      bool
}

type record struct {
	end        int
	safe       *strings.Builder
	lastMasked bool
	lastPath   bool
	copies     int
}

func NewStream(m *Matcher) *Stream { return &Stream{matcher: m} }

// Push returns complete sanitized records in original order. Empty records do
// not advance matching; repeated empty boundaries use a count, not growing state.
func (s *Stream) Push(payload string) []string {
	return s.push(payload, false)
}

func (s *Stream) push(payload string, completeField bool) []string {
	end := len(s.raw) + len(payload)
	if n := len(s.records); len(payload) == 0 && n > 0 && s.records[n-1].end == end {
		s.records[n-1].copies++
	} else {
		s.records = append(s.records, record{end: end, safe: &strings.Builder{}})
	}
	var out []string
	// Keep one logical record/marker run while scanning bounded input chunks.
	// The record end includes not-yet-read bytes; drain cannot complete it early.
	for offset := 0; ; {
		next := offset + (32 << 10)
		if next > len(payload) {
			next = len(payload)
		}
		chunk := payload[offset:next]
		s.raw = append(s.raw, chunk...)
		s.masked = append(s.masked, make([]bool, len(chunk))...)
		s.maskLiterals()
		// An atomic field has no continuation. Finish its last chunk before
		// literal carry can split a policy token at a matching secret prefix.
		if completeField && next == len(payload) {
			return append(out, s.finish(false)...)
		}
		pending := max(s.literalPrefixLen(), s.matcher.pendingTokenLen(s.raw, tokenEdges{left: !s.insideToken}))
		cut := len(s.raw) - pending
		if s.policy != nil && s.policyRecords {
			cut = s.policy.recordCut(s.raw, cut)
			start := 0
			for _, record := range s.records {
				end := min(record.end, cut)
				if end > start {
					for _, iv := range s.policy.masks(s.raw[start:end], end-start, false) {
						s.applyMasks([][2]int{{start + iv[0], start + iv[1]}})
					}
				}
				if end == record.end && s.policyLines {
					s.policy.pemTail = ""
				}
				start = end
				if end == cut {
					break
				}
			}
		} else if s.policy != nil {
			policyCut := s.policy.cut(s.raw, false)
			if cut < policyCut {
				policyCut = bytes.LastIndexByte(s.raw[:cut], '\n') + 1
			}
			cut = policyCut
			s.applyMasks(s.policy.masks(s.raw, cut, false))
		}
		out = append(out, s.drain(cut)...)
		offset = next
		if offset == len(payload) {
			break
		}
	}
	return out
}

// Finish supplies the final token boundary and masks unresolved substring-secret
// prefixes, since late output cannot justify releasing those prefixes raw.
func (s *Stream) Finish() []string { return s.finish(true) }

// FinishField ends a complete value with no continuation and starts the next
// field at a token boundary. It masks trailing secret prefixes at least
// MinEnvValueLen bytes long or starting at a token boundary, protecting both
// admissible-length fragments and truncated whole tokens. Short prefixes
// within words stay readable. Streaming sources must use Finish.
func (s *Stream) FinishField() []string {
	prefix := s.literalPrefixLen()
	edges := tokenEdges{left: !s.insideToken}
	if prefix >= MinEnvValueLen || edges.startsAt(s.raw, len(s.raw)-prefix) {
		s.maskTrailingPrefix(prefix)
	}
	out := s.finish(false)
	s.insideToken = false
	return out
}

func (s *Stream) finish(maskPrefix bool) []string {
	s.maskIntervals(tokenEdges{left: !s.insideToken, right: true}, true)
	if s.policy != nil {
		s.applyMasks(s.policy.masks(s.raw, len(s.raw), true))
	}
	if maskPrefix {
		s.maskTrailingPrefix(s.literalPrefixLen())
	}
	return s.drainPaths(len(s.raw), true)
}

func (s *Stream) maskTrailingPrefix(prefix int) {
	for i := len(s.masked) - prefix; i < len(s.masked); i++ {
		s.masked[i] = true
	}
}

func (s *Stream) drain(cut int) []string {
	return s.drainPaths(cut, false)
}

func (s *Stream) drainPaths(cut int, final bool) []string {
	var pathMasks, aliasRemainder []bool
	var aliases map[int]int
	if s.maskPaths {
		pathMasks = make([]bool, len(s.raw))
		aliasRemainder = make([]bool, len(s.raw))
		aliases = map[int]int{}
		if s.pathOpen {
			end := 0
			for end < len(s.raw) && !diagnosticFilenameTerminator(s.raw[end:]) {
				end++
			}
			for n := 0; n < end; n++ {
				pathMasks[n] = true
			}
			s.pathOpen = end >= cut && !final
		}
		for _, span := range s.paths.spans(s.raw, final) {
			if span.aliasEnd > 0 {
				masked := false
				for n := span.start; n < span.aliasEnd; n++ {
					masked = masked || s.masked[n]
				}
				if !masked && span.aliasEnd <= cut {
					aliases[span.start] = span.aliasEnd
					for n := span.start + 1; n < span.aliasEnd; n++ {
						aliasRemainder[n] = true
					}
					continue
				}
			}
			for n := span.start; n < span.end; n++ {
				pathMasks[n] = true
			}
			if span.start < cut && span.end >= cut && !final {
				s.pathOpen = true
			}
		}
	}
	var out []string
	start := 0
	completed := 0
	for i := range s.records {
		r := &s.records[i]
		stop := r.end
		if stop > cut {
			stop = cut
		}
		for j := start; j < stop; j++ {
			if _, ok := aliases[j]; ok {
				r.safe.WriteString("<root>")
				r.lastMasked, r.lastPath = false, false
			} else if len(aliasRemainder) > j && aliasRemainder[j] {
				continue
			} else if len(pathMasks) > j && pathMasks[j] {
				if !r.lastPath {
					r.safe.WriteString("<path>")
				}
				r.lastPath, r.lastMasked = true, false
			} else if s.masked[j] {
				if !r.lastMasked {
					r.safe.WriteString(Marker)
				}
				r.lastMasked = true
				r.lastPath = false
			} else {
				r.safe.WriteByte(s.raw[j])
				r.lastMasked = false
				r.lastPath = false
			}
		}
		if r.end > cut {
			break
		}
		out = append(out, r.safe.String())
		for c := 0; c < r.copies; c++ {
			out = append(out, "")
		}
		start = r.end
		completed++
	}
	// Allocate the small carry separately: never retain a large payload backing array.
	s.fragmentScan = max(0, s.fragmentScan-cut)
	if cut > 0 {
		s.insideToken = !tokenSeparator(s.raw[cut-1])
	}
	s.raw = append([]byte(nil), s.raw[cut:]...)
	s.masked = append([]bool(nil), s.masked[cut:]...)
	for i := completed; i < len(s.records); i++ {
		s.records[i].end -= cut
	}
	copy(s.records, s.records[completed:])
	for i := len(s.records) - completed; i < len(s.records); i++ {
		s.records[i] = record{}
	}
	s.records = s.records[:len(s.records)-completed]
	return out
}

// Mode selects exact ownership or unframed shared-descriptor sanitization.
type Mode uint8

const (
	Exact Mode = iota
	SharedFragments
)

type StreamOptions struct {
	Mode     Mode
	Patterns bool
	// Paths enables observer-specific absolute-path masking. The zero value
	// preserves paths in ordinary CLI and protocol diagnostics.
	Paths bool
	// TrustedRoots are copied lexical project-root capabilities. RootAliases
	// renders their prefixes; CachePaths forbids all root exceptions and aliases.
	// These options apply only when Paths is enabled.
	TrustedRoots []string
	RootAliases  bool
	CachePaths   bool
	// PolicyRecords treats typed producer records as pattern boundaries without
	// inserting delimiters into exact matching. Only an incomplete PEM candidate
	// delays otherwise ordinary records; PEM state survives boundaries.
	PolicyRecords bool
	// PolicyLines preserves physical line boundaries for policy context without
	// changing exact record matching or its public record spelling.
	PolicyLines bool
}

func NewStreamWithOptions(m *Matcher, options StreamOptions) *Stream {
	s := NewStream(m)
	s.mode = options.Mode
	if s.mode == SharedFragments {
		m.fragmentKeys()
	}
	s.policyRecords = options.PolicyRecords
	s.policyLines = options.PolicyLines
	s.maskPaths = options.Paths
	s.paths = diagnosticPaths{roots: trustedDiagnosticRoots(options.TrustedRoots), aliases: options.RootAliases, cache: options.CachePaths}
	if options.Patterns {
		s.policy = &PatternPolicy{}
	}
	return s
}
func (s *Stream) UsePatternPolicy(p *PatternPolicy) { s.policy = p }

// UpdateMatcher preserves undecidable original bytes and accumulated masks.
func (s *Stream) UpdateMatcher(m *Matcher) {
	if s.matcher == m {
		return
	}
	s.matcher = m
	s.fragmentScan = 0
	s.maskLiterals()
}
func (s *Stream) applyMasks(ivs [][2]int) {
	for _, iv := range ivs {
		for n := iv[0]; n < iv[1]; n++ {
			s.masked[n] = true
		}
	}
}
func (s *Stream) maskLiterals() {
	if s.mode == SharedFragments {
		fragments := s.matcher.fragmentKeys()
		if len(fragments) != 0 {
			for s.fragmentScan+MinEnvValueLen <= len(s.raw) {
				start := s.fragmentScan
				end := start + MinEnvValueLen
				if containsFragmentPrefix(fragments, s.raw[start:end]) {
					for n := start; n < end; n++ {
						s.masked[n] = true
					}
				}
				s.fragmentScan++
			}
		}
	}
	s.maskIntervals(tokenEdges{left: !s.insideToken}, s.mode == SharedFragments)
}

func (s *Stream) literalPrefixLen() int {
	if s.mode != SharedFragments {
		return s.matcher.prefixLen(s.raw)
	}
	fragments := s.matcher.fragmentKeys()
	if len(fragments) == 0 {
		return 0
	}
	for size := min(MinEnvValueLen-1, len(s.raw)); size > 0; size-- {
		if containsFragmentPrefix(fragments, s.raw[len(s.raw)-size:]) {
			return size
		}
	}
	return 0
}

func (s *Stream) maskIntervals(edges tokenEdges, shortOnly bool) {
	intervals, workspace := s.matcher.intervals(s.raw, s.workspace, edges, shortOnly)
	s.workspace = workspace
	s.applyMasks(intervals)
}

// ReplaceWithPolicy preserves Replace's complete atomic-field semantics (e.g.
// protocol codes and keys) while planning policy masks on original bytes. This
// is not a stream flush: all streaming sources must use Finish's prefix mask.
// Matching, bounded scanning and emission still belong to the same Stream.
func (m *Matcher) ReplaceWithPolicy(text string) string {
	s := NewStreamWithOptions(m, StreamOptions{Patterns: true, PolicyRecords: true})
	return strings.Join(s.push(text, true), "")
}
