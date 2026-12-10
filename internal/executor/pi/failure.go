package pi

import (
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

func classifyProviderError(message string) (code string, rateLimited bool) {
	if len(message) < 4 || message[3] != ':' {
		return executor.EvidenceUnavailable, false
	}
	switch status := message[:3]; status {
	case "401", "403":
		return executor.EvidenceProviderAuth, false
	case "429":
		return executor.EvidenceProviderUnavailable, true
	default:
		if status[0] == '5' && digit(status[1]) && digit(status[2]) {
			return executor.EvidenceProviderUnavailable, false
		}
		return executor.EvidenceUnavailable, false
	}
}

func digit(value byte) bool { return value >= '0' && value <= '9' }

func streamFailure(code string, rateLimited bool) error {
	reason := executor.EscalationReasonEngineCrash
	switch {
	case code == executor.EvidenceProviderUnavailable && rateLimited:
		reason = executor.EngineRateLimited
	case code == executor.EvidenceProviderAuth:
		reason = executor.EngineUnauthenticated
	}
	return &cliexec.ObservedExitFailure{Reason: reason, Code: code}
}

// credentialRefusals are the line-leading messages with which pi refuses to
// start because it has no usable provider credential. The refusal comes before
// any request, so it appears only on stderr and never as a stream record.
var credentialRefusals = []string{
	"No API key found for ",
	"No API key for provider:",
	"No credentials stored for ",
	"No providers logged in.",
}

// refusedForCredential reports whether stderr carries one of pi's credential
// refusals at the start of a line. A mention elsewhere, such as in relayed tool
// output, does not count.
func refusedForCredential(stderr string) bool {
	for line := range strings.SplitSeq(stderr, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range credentialRefusals {
			if strings.HasPrefix(line, prefix) {
				return true
			}
		}
	}
	return false
}
