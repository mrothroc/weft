package install

import (
	"fmt"
	"strings"
)

// Provenance + frontmatter helpers shared by per-file
// adapters (claude-code skills+slash, cursor rules).
//
// Every weft-managed file carries a provenance HTML comment immediately
// after any YAML frontmatter so an operator inspecting the file knows it
// was produced by weft and which plugin/asset it traces back to.
//
// We use HTML comments (not extra YAML keys) because:
//   - Markdown renderers leave them as-is (no visible noise).
//   - They survive round-tripping through tools that re-emit frontmatter.
//   - They work in both frontmatter-bearing and pure-markdown files
//     (the cursor renderer and the claude-code renderer share the same
//     header format).

// provenanceHeader is the canonical wording. Format MUST stay stable —
// tests and operators parse it. The hash is the rendered content's
// short prefix (first 12 hex chars); the index carries the full hash.
type provenanceHeader struct {
	SourcePlugin     string
	SourceID         string
	RequestedStem    string
	FinalStem        string
	ContentHashShort string
}

// String renders the canonical HTML comment used as the provenance line.
//
// Example:
//
//	<!-- weft-managed: source=weft-platform/custom-workflow stem=custom-workflow hash=sha256:0123456789ab -->
//
// When RequestedStem != FinalStem (namespace conflict resolution
// renamed the install filename), the rendering shows the rename:
//
//	stem=custom-workflow→weft-platform-custom-workflow
func (p provenanceHeader) String() string {
	return fmt.Sprintf(
		"<!-- weft-managed: source=%s/%s stem=%s hash=%s -->",
		p.SourcePlugin, p.SourceID, p.stem(), p.ContentHashShort,
	)
}

func (p provenanceHeader) stem() string {
	if p.FinalStem != "" && p.FinalStem != p.RequestedStem {
		return fmt.Sprintf("%s→%s", p.RequestedStem, p.FinalStem)
	}
	return p.RequestedStem
}

// shortHash returns the first 12 hex chars of a "sha256:<hex>" string.
// The provenance comment uses this short form for human-readable
// scanning; the index always carries the full hash.
func shortHash(full string) string {
	const prefix = "sha256:"
	if !strings.HasPrefix(full, prefix) {
		return full
	}
	hex := full[len(prefix):]
	if len(hex) > 12 {
		hex = hex[:12]
	}
	return prefix + hex
}

// splitFrontmatter parses a markdown blob into (frontmatter, body)
// halves. Frontmatter is delimited by a leading `---\n` and a trailing
// `\n---\n` (or `---` at EOF). If the input does not start with `---`,
// frontmatter is empty and body is the full input.
//
// Returns the raw frontmatter bytes WITHOUT the surrounding `---`
// fences so callers can either pass them through or replace them.
func splitFrontmatter(in []byte) (frontmatter, body []byte) {
	const fence = "---"
	s := string(in)
	if !strings.HasPrefix(s, fence) {
		return nil, in
	}
	// Find the next `---` line after the opener.
	rest := s[len(fence):]
	// Allow either `---\n...` (immediate newline) or `---<crlf>...`
	if strings.HasPrefix(rest, "\r\n") {
		rest = rest[2:]
	} else if strings.HasPrefix(rest, "\n") {
		rest = rest[1:]
	} else {
		// Not a frontmatter delimiter — just three dashes inline.
		return nil, in
	}
	// Search for closing fence on its own line.
	closeIdx := indexLine(rest, fence)
	if closeIdx < 0 {
		// Unterminated frontmatter — treat as body.
		return nil, in
	}
	fmBytes := rest[:closeIdx]
	// Skip the closing fence and any trailing newline.
	bodyStart := closeIdx + len(fence)
	if bodyStart < len(rest) {
		if strings.HasPrefix(rest[bodyStart:], "\r\n") {
			bodyStart += 2
		} else if strings.HasPrefix(rest[bodyStart:], "\n") {
			bodyStart++
		}
	}
	return []byte(fmBytes), []byte(rest[bodyStart:])
}

// indexLine returns the byte index in s where `target` appears at the
// start of a line, or -1 if absent. Used to find the closing `---`
// fence of a frontmatter block.
func indexLine(s, target string) int {
	pos := 0
	for {
		// Each iteration considers the substring s[pos:].
		if strings.HasPrefix(s[pos:], target) {
			// Confirm `target` ends at a line boundary.
			endIdx := pos + len(target)
			if endIdx == len(s) {
				return pos
			}
			if s[endIdx] == '\n' || s[endIdx] == '\r' {
				return pos
			}
		}
		nl := strings.IndexByte(s[pos:], '\n')
		if nl < 0 {
			return -1
		}
		pos += nl + 1
		if pos >= len(s) {
			return -1
		}
	}
}

// renderWithProvenance assembles a final per-file artifact:
//
//	<frontmatter as `---\n…\n---\n` if non-empty>
//	<provenance HTML comment>
//	<blank line>
//	<body>
//
// The provenance comment is always inserted; callers cannot opt out.
// If frontmatter is empty/nil, the comment leads the file.
//
// The function ensures the output ends with a single trailing newline
// so atomicWrite produces files that play well with text editors.
func renderWithProvenance(frontmatter, body []byte, header provenanceHeader) []byte {
	var b strings.Builder
	if len(frontmatter) > 0 {
		fm := strings.TrimRight(string(frontmatter), "\r\n")
		b.WriteString("---\n")
		b.WriteString(fm)
		b.WriteString("\n---\n")
	}
	b.WriteString(header.String())
	b.WriteString("\n\n")
	bodyTrimmed := strings.TrimRight(string(body), "\r\n")
	b.WriteString(bodyTrimmed)
	b.WriteString("\n")
	return []byte(b.String())
}
