package mcp

import (
	"encoding/json"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/freshness"
)

// daemonFreshness is host evidence, separate from tool payloads and workflow
// guidance. Keep the same keys on pass and refusal, including unknown values.
type daemonFreshness struct {
	Freshness       string `json:"freshness"`
	Reason          string `json:"reason"`
	EvaluationMode  string `json:"evaluation_mode"`
	BinaryPath      string `json:"binary_path"`
	BinaryModtime   string `json:"binary_modtime"`
	DaemonStarted   string `json:"daemon_started"`
	CheckedAt       string `json:"checked_at"`
	AssessmentScope string `json:"assessment_scope"`
	CacheTTLSeconds int    `json:"cache_ttl_seconds"`
	PID             int    `json:"pid"`
	// CurrencyScope is the machine discriminator. Reason stays a token.
	// CurrencyNotice is the human sentence, empty except distribution current.
	CurrencyScope  string `json:"currency_scope"`
	CurrencyNotice string `json:"currency_notice"`
}

func daemonFreshnessEnvelope(s stalenessStatus, pid int) daemonFreshness {
	f := daemonFreshness{
		Freshness: s.freshness, Reason: s.reason, EvaluationMode: s.mode,
		BinaryPath: s.path, BinaryModtime: freshnessTimestamp(s.diskMod),
		DaemonStarted: freshnessTimestamp(s.startTime), CheckedAt: freshnessTimestamp(s.checkedAt),
		AssessmentScope: "admission_snapshot", CacheTTLSeconds: int(stalenessCacheTTL / time.Second), PID: pid,
	}
	if s.freshness == string(freshness.StateDisabled) {
		f.Reason = string(freshness.ReasonStalenessCheckDisabled)
		f.EvaluationMode = string(freshness.ModeDisabled)
		f.CurrencyScope = string(freshness.CurrencyNotAssessed)
		return f
	}
	// currency_scope is what this assessment established, not a relabel of mode.
	// A refusal established nothing, including a distribution refusal.
	switch {
	case s.freshness == string(freshness.StateCurrent) && s.mode == string(freshness.ModeDistribution):
		f.CurrencyScope = string(freshness.CurrencyImageIdentity)
		f.CurrencyNotice = publicationWindowNotice
	case s.freshness == string(freshness.StateCurrent) && s.mode == string(freshness.ModeSource):
		f.CurrencyScope = string(freshness.CurrencySourceRevision)
	default:
		f.CurrencyScope = string(freshness.CurrencyNotAssessed)
	}
	return f
}

// publicationWindowNotice is operator text for an admitted distribution current.
// It is never written into Reason.
const publicationWindowNotice = "current means this image was not replaced; it does not mean the binary contains main. Host binaries publish only on v* tags (.github/workflows/release.yml); merge CI verifies and publishes no host binary (.github/workflows/ci.yml)."

// decorateResultWithDaemonFreshness appends evidence without reserializing any
// existing block. In particular, Content[0] and host document bytes stay intact.
// The caller must pass through Go errors before invoking this helper.
func decorateResultWithDaemonFreshness(result *gomcp.CallToolResult, freshness daemonFreshness) *gomcp.CallToolResult {
	var decorated gomcp.CallToolResult
	if result != nil {
		decorated = *result
	}
	// This fixed shape contains only strings and integers: Marshal cannot fail.
	encoded, _ := json.Marshal(struct {
		Freshness daemonFreshness `json:"daemon_freshness"`
	}{freshness})
	content := make([]gomcp.Content, len(decorated.Content)+1)
	copy(content, decorated.Content)
	content[len(content)-1] = gomcp.TextContent{Type: "text", Text: string(encoded)}
	decorated.Content = content
	return &decorated
}
