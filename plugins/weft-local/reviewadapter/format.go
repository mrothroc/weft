package reviewadapter

import (
	"encoding/json"
	"fmt"
	"strings"

	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// FormatMCP formats a ReviewResponse as JSON for MCP tool output.
// It adds a summary field with severity counts alongside the standard
// response fields.
func FormatMCP(resp *ReviewResponse) (string, error) {
	output := map[string]any{
		"status":   resp.Status,
		"findings": resp.Findings,
		"summary":  buildSummary(resp),
	}
	data, err := json.Marshal(output)
	if err != nil {
		return "", fmt.Errorf("failed to marshal review response: %w", err)
	}
	return string(data), nil
}

// FormatCLI formats a ReviewResponse as human-readable text for CLI output.
func FormatCLI(resp *ReviewResponse) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Review Status: %s\n", strings.ToUpper(strings.ReplaceAll(resp.Status, "_", " ")))
	fmt.Fprintln(&b)

	if len(resp.Findings) == 0 {
		fmt.Fprintln(&b, "No findings.")
	} else {
		counts := countSeverities(resp.Findings)
		fmt.Fprintf(&b, "Findings: %s\n", formatCounts(counts))
		fmt.Fprintln(&b)

		for i, f := range resp.Findings {
			fmt.Fprintf(&b, "  %d. [%s] %s\n", i+1, strings.ToUpper(f.Severity), f.Message)
			fmt.Fprintf(&b, "     Category: %s\n", f.Category)
			fmt.Fprintf(&b, "     Recommendation: %s\n", f.RecommendationText())
			if i < len(resp.Findings)-1 {
				fmt.Fprintln(&b)
			}
		}
	}

	return b.String()
}

func buildSummary(resp *ReviewResponse) string {
	if len(resp.Findings) == 0 {
		return fmt.Sprintf("Review %s with no findings", resp.Status)
	}
	counts := countSeverities(resp.Findings)
	return fmt.Sprintf("Review %s: %s", resp.Status, formatCounts(counts))
}

type severityCounts struct {
	critical int
	warning  int
	info     int
}

func countSeverities(findings []pluginreview.Finding) severityCounts {
	var c severityCounts
	for _, f := range findings {
		switch pluginreview.NormalizeSeverity(f.Severity) {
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

func formatCounts(c severityCounts) string {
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
