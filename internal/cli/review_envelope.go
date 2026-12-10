// Package cli — review_envelope.go formats neutral core/result.Result
// envelopes for CLI text + JSON output. The four AC-targeted CLI review
// command files consume reviews only through coreresult.Result and call into
// these helpers for rendering; no weft-local types are read in this file.
//
// Byte-compat contract: the rendered text and JSON shapes match the legacy
// formatGateReviewCLI / formatGateReviewJSON helpers that were retired by an
// earlier neutralization refactor. The baseline is locked down by
// TestReviewEnvelopeFormatBaseline.
package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/internal/provenance"
)

// reviewEnvelopeFinding mirrors the JSON-on-the-wire shape that the legacy
// pluginreview.Finding emitted from CLI review commands. Defined locally so
// review_envelope.go has no weft-local dependency while preserving byte-compat
// for users that parse weft CLI JSON.
type reviewEnvelopeFinding struct {
	Severity       string `json:"severity"`
	Category       string `json:"category"`
	File           string `json:"file,omitempty"`
	Line           int    `json:"line,omitempty"`
	Message        string `json:"message"`
	Recommendation string `json:"recommendation"`
	TaskID         string `json:"task_id,omitempty"`
	Source         string `json:"source,omitempty"`
	ActionClass    string `json:"action_class,omitempty"`
}

// reviewEnvelopeDetails is the subset of the rich plugin DTO the CLI
// formatters read out of coreresult.Result.Details. Plugins serialize their
// full DTO into Details as JSON; we decode only the fields the CLI surfaces
// so this file does not depend on any plugin's type definitions.
//
// Score is *float64 so we can distinguish "not present in the producer DTO"
// (nil — header line should be omitted) from "explicitly 0.0" (non-nil
// pointer to 0 — header line must still render because 0.0 is a legitimate
// reviewer score). The pre-fix float64 zero-value collapsed those two cases
// together, silently hiding legitimate 0.0 scores.
type reviewEnvelopeDetails struct {
	Source       string                  `json:"source"`
	ReviewSource provenance.SourceInfo   `json:"review_source,omitempty"`
	Provider     string                  `json:"provider,omitempty"`
	Mode         string                  `json:"mode,omitempty"`
	Trust        string                  `json:"trust,omitempty"`
	ReviewKind   string                  `json:"review_kind,omitempty"`
	Score        *float64                `json:"score,omitempty"`
	Disposition  string                  `json:"disposition"`
	Findings     []reviewEnvelopeFinding `json:"findings"`
}

// decodeReviewEnvelope unmarshals the producer's rich DTO from Details and
// returns the subset the CLI surfaces. Returns the zero value on missing or
// malformed Details — callers should still render the neutral envelope's
// Passed / Reason fields when present.
func decodeReviewEnvelope(details []byte) reviewEnvelopeDetails {
	var d reviewEnvelopeDetails
	if len(details) == 0 {
		return d
	}
	_ = json.Unmarshal(details, &d) // best-effort; CLI tolerates missing fields
	return d
}

// dispositionToStatus maps the rich disposition string ("APPROVED" /
// "NEEDS_REVISION") into the lowercase status string the legacy CLI JSON
// surfaced ("approved" / "needs_revision"). Unknown dispositions pass
// through unchanged so the CLI stays forward-compatible with new producers.
func dispositionToStatus(disposition string) string {
	switch disposition {
	case "APPROVED":
		return "approved"
	case "NEEDS_REVISION":
		return "needs_revision"
	default:
		return disposition
	}
}

// formatCoreResultText renders a neutral coreresult.Result envelope as the
// human-readable text shape the legacy formatGateReviewCLI produced. The
// header carries Source / Score / Result (the producer's disposition string)
// and is followed by the Review Status block + findings.
//
// Header rendering is per-field: each of Source / Score / Result is
// emitted only when the corresponding DTO field is populated (non-empty
// string, non-zero score). When all three are empty/zero the entire
// header block (including its trailing blank line) is skipped — this is
// a later cleanup of output clutter for status-only envelopes. A populated
// baseline still renders the full header verbatim; the byte-compat baseline
// test (TestReviewEnvelopeFormatBaseline) locks that down.
//
// Pass nil details to render only the headerless body (the legacy path also
// tolerates a nil result).
func formatCoreResultText(details reviewEnvelopeDetails, status string) string {
	var b strings.Builder
	// Header — only emit lines for populated fields, and skip the
	// trailing blank line entirely when nothing was emitted. This
	// avoids the legacy "Source: \nScore:  0.0\nResult: \n" clutter
	// when the producer DTO carries no rich details (e.g. status-only
	// envelopes from deterministic gates).
	headerWritten := false
	if details.Source != "" {
		fmt.Fprintf(&b, "Source: %s\n", details.Source)
		headerWritten = true
	}
	sourceInfo := normalizeCLIReviewSource(details)
	if sourceInfo.Mode != "" {
		fmt.Fprintf(&b, "Mode: %s\n", sourceInfo.Mode)
		headerWritten = true
	}
	if sourceInfo.Provider != "" && sourceInfo.Provider != details.Source {
		fmt.Fprintf(&b, "Provider: %s\n", sourceInfo.Provider)
		headerWritten = true
	}
	if sourceInfo.Trust != "" {
		fmt.Fprintf(&b, "Trust: %s\n", sourceInfo.Trust)
		headerWritten = true
	}
	if sourceInfo.ReviewKind != "" {
		fmt.Fprintf(&b, "Review Kind: %s\n", sourceInfo.ReviewKind)
		headerWritten = true
	}
	// Render the Score line whenever the producer set the field, even
	// when it set it to 0.0. nil means "field absent in the DTO" and is
	// the only signal that suppresses the line. (Pre-fix this was a
	// `details.Score != 0` check that swallowed legitimate 0.0 scores.)
	if details.Score != nil {
		fmt.Fprintf(&b, "Score:  %.1f\n", *details.Score)
		headerWritten = true
	}
	if details.Disposition != "" {
		fmt.Fprintf(&b, "Result: %s\n", details.Disposition)
		headerWritten = true
	}
	if headerWritten {
		fmt.Fprintln(&b)
	}

	fmt.Fprintf(&b, "Review Status: %s\n", strings.ToUpper(strings.ReplaceAll(status, "_", " ")))
	fmt.Fprintln(&b)

	if len(details.Findings) == 0 {
		fmt.Fprintln(&b, "No findings.")
		return b.String()
	}

	counts := countEnvelopeSeverities(details.Findings)
	fmt.Fprintf(&b, "Findings: %s\n", formatEnvelopeCounts(counts))
	fmt.Fprintln(&b)

	for i, f := range details.Findings {
		fmt.Fprintf(&b, "  %d. [%s] %s\n", i+1, strings.ToUpper(f.Severity), f.Message)
		fmt.Fprintf(&b, "     Category: %s\n", f.Category)
		fmt.Fprintf(&b, "     Recommendation: %s\n", f.Recommendation)
		if i < len(details.Findings)-1 {
			fmt.Fprintln(&b)
		}
	}
	return b.String()
}

// formatCoreResultJSON renders the JSON shape the legacy
// formatGateReviewJSON helper produced: a flat object with status, findings,
// source, score, and disposition.
func formatCoreResultJSON(details reviewEnvelopeDetails, status string) (string, error) {
	// JSON byte-compat (TestReviewEnvelopeFormatBaseline) requires the
	// "score" key to always be present as a number — the legacy emitter
	// rendered the float64 zero-value as `"score": 0` when the producer
	// didn't supply one. Preserve that: nil pointer -> 0; non-nil
	// pointer -> the dereferenced value (including explicit 0.0).
	scoreValue := 0.0
	if details.Score != nil {
		scoreValue = *details.Score
	}
	sourceInfo := normalizeCLIReviewSource(details)
	output := map[string]any{
		"status":        status,
		"findings":      details.Findings,
		"source":        details.Source,
		"review_source": sourceInfo,
		"provider":      sourceInfo.Provider,
		"mode":          sourceInfo.Mode,
		"trust":         sourceInfo.Trust,
		"review_kind":   sourceInfo.ReviewKind,
		"score":         scoreValue,
		"disposition":   details.Disposition,
	}
	if details.Findings == nil {
		// Match the legacy resp.Findings shape, which serialized nil findings
		// as an empty array on the wire (the response had a non-nil but empty
		// slice). MarshalIndent renders nil maps and nil slices as null; the
		// legacy CLI emitted an array, so preserve that.
		output["findings"] = []reviewEnvelopeFinding{}
	}
	data, err := json.MarshalIndent(output, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshaling review: %w", err)
	}
	return string(data), nil
}

func normalizeCLIReviewSource(details reviewEnvelopeDetails) provenance.SourceInfo {
	source := details.Source
	if strings.TrimSpace(source) == "" {
		source = details.ReviewSource.Source
	}
	info := provenance.NormalizeSource(source, "")
	if details.ReviewSource.Source != "" {
		info.Source = details.ReviewSource.Source
	}
	if details.ReviewSource.Provider != "" {
		info.Provider = details.ReviewSource.Provider
	}
	if details.ReviewSource.Mode != "" {
		info.Mode = details.ReviewSource.Mode
	}
	if details.ReviewSource.Trust != "" {
		info.Trust = details.ReviewSource.Trust
	}
	if details.ReviewSource.ReviewKind != "" {
		info.ReviewKind = details.ReviewSource.ReviewKind
	}
	if details.Provider != "" {
		info.Provider = details.Provider
	}
	if details.Mode != "" {
		info.Mode = details.Mode
	}
	if details.Trust != "" {
		info.Trust = details.Trust
	}
	if details.ReviewKind != "" {
		info.ReviewKind = details.ReviewKind
	}
	return info
}

type envelopeSeverityCounts struct {
	critical int
	warning  int
	info     int
}

func countEnvelopeSeverities(findings []reviewEnvelopeFinding) envelopeSeverityCounts {
	var c envelopeSeverityCounts
	for _, f := range findings {
		switch strings.ToUpper(strings.TrimSpace(f.Severity)) {
		case "CRITICAL":
			c.critical++
		case "HIGH", "MEDIUM", "WARNING":
			c.warning++
		case "LOW", "INFO":
			c.info++
		}
	}
	return c
}

func formatEnvelopeCounts(c envelopeSeverityCounts) string {
	var parts []string
	if c.critical > 0 {
		parts = append(parts, fmt.Sprintf("%d critical", c.critical))
	}
	if c.warning > 0 {
		parts = append(parts, fmt.Sprintf("%d warning", c.warning))
	}
	if c.info > 0 {
		parts = append(parts, fmt.Sprintf("%d info", c.info))
	}
	if len(parts) == 0 {
		return "no findings"
	}
	return strings.Join(parts, ", ")
}
