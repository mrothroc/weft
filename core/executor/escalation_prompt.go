package executor

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/internal/boundedtext"
)

// EscalationSource distinguishes direct requests from gate and diagnostic text.
type EscalationSource string

const (
	GatePrompt       EscalationSource = "gate"
	EnginePrompt     EscalationSource = "engine"
	HandlerPrompt    EscalationSource = "handler"
	DisputePrompt    EscalationSource = "dispute"
	DiagnosticPrompt EscalationSource = "diagnostic"
)

// EscalationPromptInput contains evidence, never workflow instructions.
type EscalationPromptInput struct {
	Source                                     EscalationSource
	Reason, Gate, State, TaskID, Engine, Model string
	Class, Cause, Action, Omega, Threshold     string
	PolicyQuestion, EngineQuestion, Detail     string
	Used, Limit                                int
	Findings                                   []gate.Violation
	Options                                    []string
}

// EscalationPrompt separates the provider reply from the contextual request.
type EscalationPrompt struct {
	Title, Description, Question, PolicyReply string
	Options                                   []string
	// FindingDetail holds the complete publication-safe text when the preview omits evidence.
	FindingDetail string
}

func (p EscalationPrompt) Apply(e *EscalationEvent) {
	e.Question = p.Question
	e.Options = slices.Clone(p.Options)
	e.Metadata = p.Metadata(e.Metadata, e.Reason)
}

func (p EscalationPrompt) Metadata(original map[string]string, reason string) map[string]string {
	metadata := maps.Clone(original)
	if metadata == nil {
		metadata = map[string]string{}
	}
	metadata["decision_title"] = p.Title
	metadata["decision_description"] = p.Description
	if p.FindingDetail != "" {
		metadata["finding_detail"] = p.FindingDetail
	} else {
		delete(metadata, "finding_detail")
	}
	if metadata["reason"] == "" {
		metadata["reason"] = reason
	}
	return metadata
}

func excerpt(s string, n int) string {
	text, _ := clippedExcerpt(s, n)
	return text
}

func clippedExcerpt(s string, n int) (string, bool) {
	text, cut := boundedtext.Normalize(strings.TrimSpace(s), n)
	if cut {
		prefix := strings.TrimSuffix(text, "...")
		if i := strings.LastIndexByte(prefix, '['); i >= 0 && strings.HasPrefix("[REDACTED]", prefix[i:]) && prefix[i:] != "[REDACTED]" {
			return prefix[:i] + "...", true
		}
	}
	return strings.TrimSpace(text), cut
}

type promptFinding struct {
	kind, message string
}

const findingTypeSeparator = " – "

// Apply the host publication policy to whole fields, including paths and
// credentials beyond the preview. A missing policy must never expose raw text.
func promptFindings(ctx context.Context, vs []gate.Violation) []promptFinding {
	field := func(raw string) string {
		safe := SanitizeFinding(ctx, raw)
		text, _ := boundedtext.Normalize(safe, max(3, len(safe)))
		return strings.TrimSpace(text)
	}
	var findings []promptFinding
	for _, v := range vs {
		if strings.TrimSpace(v.Description) == "" && strings.TrimSpace(v.Type) == "" {
			continue
		}
		findings = append(findings, promptFinding{field(v.Type), field(v.Description)})
	}
	return findings
}

func findingDetail(findings []promptFinding) string {
	var b strings.Builder
	for i, v := range findings {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(v.kind)
		if v.kind != "" && v.message != "" {
			b.WriteString(findingTypeSeparator)
		}
		b.WriteString(v.message)
	}
	return b.String()
}

func findingSummary(findings []promptFinding, limit int) (string, bool) {
	count := len(findings)
	if count == 0 {
		return "No finding supplied.", false
	}
	first := findings[:min(2, count)]
	shortened := count > 2
	suffix := ""
	if count > 2 {
		suffix = fmt.Sprintf(" (+%d more)", count-2)
	}
	const separator = " | "
	const minMessage = 24
	size := min(192/len(first), (limit-1-len(suffix)-len(separator)*(len(first)-1))/len(first))
	if size < minMessage+len(findingTypeSeparator)+3 {
		return "", true
	}
	parts := make([]string, 0, len(first))
	for _, v := range first {
		kind, cut := clippedExcerpt(v.kind, min(32, size-minMessage-len(findingTypeSeparator)))
		shortened = shortened || cut
		if v.message == "" {
			parts = append(parts, kind)
			continue
		}
		if kind != "" {
			kind += findingTypeSeparator
		}
		message, cut := clippedExcerpt(v.message, size-len(kind))
		shortened = shortened || cut
		parts = append(parts, kind+message)
	}
	text := strings.Join(parts, separator) + suffix
	if !strings.HasSuffix(text, ".") && !strings.HasSuffix(text, "?") && !strings.HasSuffix(text, "!") {
		text += "."
	}
	return text, shortened
}

const questionLimit = 512

func (p EscalationPrompt) findingQuestion(facts, policy, ask string, findings []promptFinding) string {
	head, tail := p.Title+". "+facts, " "+ask
	if policy != "" {
		head, tail = policy+" "+head, ""
	}
	if len(findings) == 1 {
		intro := strings.TrimSpace(head) + tail + " Summary shortened. Full finding follows. "
		if len(intro)+len(p.FindingDetail) <= questionLimit {
			return intro + p.FindingDetail
		}
	}
	const notice = " Question shortened. While pending, run weft worker escalations and read metadata.finding_detail for the matching id."
	// Reserve the lookup and ask before spending the remaining bytes on evidence.
	budget := questionLimit - len(head) - len(tail) - len(notice)
	preview, _ := findingSummary(findings, min(240-len(facts), budget))
	return head + preview + tail + notice
}

// BuildEscalationPrompt is the only policy, finding and reason precedence owner.
func BuildEscalationPrompt(ctx context.Context, in EscalationPromptInput) EscalationPrompt {
	field := func(s string, n int) string {
		if sanitize, ok := ctx.Value(diagnosticSanitizerKey{}).(func(string) string); ok && sanitize != nil && s != "" {
			s = sanitize(s)
		}
		return excerpt(s, n)
	}
	fact := func(s string, n int) string {
		if v := field(s, n); v != "" {
			return v
		}
		return "unknown"
	}
	name := field(in.Gate, 48)
	if name == "" && in.Source == GatePrompt {
		name = "unknown gate"
	}
	title := strings.ToLower(strings.ReplaceAll(in.Reason, "_", " "))
	if title == "" {
		title = "review requested"
	}
	initial, width := utf8.DecodeRuneInString(title)
	title = string(unicode.ToUpper(initial)) + title[width:]
	if name != "" {
		title += " at " + name
	}
	ask, label := "What should happen next?", "Review the retained evidence"
	var description, question, policy, facts string
	var shortened []promptFinding
	switch in.Source {
	case HandlerPrompt:
		description = fmt.Sprintf("Task %s reached %s.", field(in.TaskID, 80), field(in.State, 80))
	case EnginePrompt:
		title = "Engine requests human review"
		question = field(in.EngineQuestion, questionLimit)
		description = question
		if question == "" {
			description = "The engine requested guidance."
			ask = "How should work proceed?"
		}
		label = "Follow the supplied guidance"
	case DisputePrompt:
		title = "Human review requested at " + name
		description = field(in.Detail, 240)
		ask, label = "How should the dispute be resolved?", "Review the disputed finding"
	case GatePrompt:
		switch in.Reason {
		case EscalationReasonGateUnavailable:
			title = "Gate unavailable at " + name
			description = fmt.Sprintf("Class %s. Cause %s. Policy %s.", fact(in.Class, 32), fact(in.Cause, 128), fact(in.Action, 16))
			ask, label = "How should evaluation be restored?", "Check evaluator availability"
		case EscalationReasonBudgetExhausted:
			title = "Revision budget exhausted at " + name
			description = fmt.Sprintf("Reruns %d/%d. ", in.Used, in.Limit)
			if in.Engine != "" {
				description += "Engine: " + field(in.Engine, 16) + ". "
			}
			if in.Model != "" {
				description += "Model: " + field(in.Model, 16) + ". "
			}
			ask, label = "What work remains?", "Reassess the remaining work"
		case "WEAK_ENGINE":
			description = fmt.Sprintf("Omega %s exceeds %s. ", field(in.Omega, 16), field(in.Threshold, 16))
			ask, label = "Which engine should handle this work?", "Review engine suitability"
		case EscalationReasonHumanReviewRequest:
			title = "Human review requested at " + name
			ask, label = "What should change?", "Address the reported issue"
			policy = field(in.PolicyQuestion, 160)
		}
		if in.Reason != EscalationReasonGateUnavailable {
			facts = description
			findings := promptFindings(ctx, in.Findings)
			summary, cut := findingSummary(findings, 240-len(facts))
			description += summary
			if cut {
				shortened = findings
			}
			if description == "No finding supplied." && in.Reason == EscalationReasonHumanReviewRequest {
				ask = "How should this rejection be handled?"
			}
		}
	default:
		description = title + "."
		if strings.TrimSpace(in.Detail) != "" && in.Detail != in.Reason {
			question = excerpt(in.Detail, questionLimit)
			description = question
		}
	}
	p := EscalationPrompt{Title: excerpt(title, 96), Description: excerpt(description, 240)}
	if len(shortened) > 0 {
		p.FindingDetail = findingDetail(shortened)
		question = p.findingQuestion(facts, policy, ask, shortened)
	} else if question == "" {
		contextLine := p.Title + ". " + p.Description
		if policy != "" {
			question = policy + " " + contextLine
		} else if p.Description == p.Title+"." {
			question = p.Description + " " + ask
		} else {
			question = contextLine + " " + ask
		}
	}
	p.Question = excerpt(question, questionLimit)
	p.PolicyReply = policy
	if policy == "" {
		p.PolicyReply = p.Question
	}
	for _, option := range in.Options {
		if strings.TrimSpace(option) != "" {
			p.Options = append(p.Options, option)
		}
	}
	if len(p.Options) == 0 {
		p.Options = []string{label}
	}
	return p
}

// PromptProvider is the common prompt method of both retry policy interfaces.
type PromptProvider interface {
	EscalationPrompt(string, []gate.Violation, []any, string) (string, []string)
}

// GateReviewPrompt preserves the legacy fallback wire slot and aligned policy.
func GateReviewPrompt(ctx context.Context, in EscalationPromptInput, annotations []any, provider PromptProvider) EscalationPrompt {
	in.Source, in.Reason = GatePrompt, EscalationReasonHumanReviewRequest
	base := BuildEscalationPrompt(ctx, in)
	if provider == nil {
		return base
	}
	safe := slices.Clone(in.Findings)
	for i := range safe {
		safe[i].Description = SanitizeFinding(ctx, safe[i].Description)
		safe[i].Type = SanitizeFinding(ctx, safe[i].Type)
	}
	q, opts := provider.EscalationPrompt(in.Gate, safe, annotations, base.Question)
	if q != base.Question {
		in.PolicyQuestion = q
	}
	// Old providers return this exact default even when no policy supplied choices.
	if !slices.Equal(opts, []string{"Provide the preferred approach and resume", "Request another revision with specific guidance", "Cancel or re-scope the task"}) {
		in.Options = opts
	}
	if in.PolicyQuestion == "" && len(in.Options) == 0 {
		return base
	}
	return BuildEscalationPrompt(ctx, in)
}

// CompleteEscalationPrompt supplies display fields before terminal state is frozen.
func CompleteEscalationPrompt(ctx context.Context, e *EscalationEvent) {
	if e.Reason == "" || (e.Metadata["decision_title"] != "" && e.Metadata["decision_description"] != "") {
		return
	}
	in := EscalationPromptInput{Source: DiagnosticPrompt, Reason: e.Reason, Gate: e.Metadata["gate_name"], Detail: e.Question, Options: e.Options}
	if e.Reason == EscalationReasonHumanReviewRequest {
		in.Source = EnginePrompt
		in.EngineQuestion = e.Question
	}
	BuildEscalationPrompt(ctx, in).Apply(e)
}
