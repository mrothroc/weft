package designs

import (
	"context"
	"fmt"
	"strings"
)

// Handler is the shared designs-tool implementation. Construct one per
// process; methods are safe for concurrent use as long as the wired
// dependencies are.
//
// Per-method dependency expectations (handler returns ErrInvalid up
// front when a required dependency is nil):
//
//   - Create: requires Store. Stripper defaults to NoopStripper when
//     nil so unit tests can construct a handler without ceremony.
//   - ApplyReviewTransition: requires DesignReader. DesignUpdater and
//     TaskTransitions are both OPTIONAL — when an adapter only wires
//     one side, the handler skips the other side cleanly (reports it
//     in the result so the caller can log).
//
// The dependency split keeps adapters free to wire only the methods
// they need: cloud's create path uses Store + Stripper, its review
// path uses DesignReader + DesignUpdater + TaskTransitions. Local
// wires all four for the full pipeline. The shared handler stays
// gate-coupling-free: the adapter-supplied closures own the gate
// logic; the shared handler owns the SEQUENCING (TaskTransitions fires
// only when the design transition did not fail).
type Handler struct {
	Store    DesignStore
	Stripper FramingStripper

	// Review-transition pipeline dependencies. All three are independent of the
	// create path; an adapter that only does create can leave them
	// nil. ApplyReviewTransition refuses with ErrInvalid when
	// DesignReader is nil but tolerates either side of the
	// updater/transitioner pair being absent.
	DesignReader    DesignReader
	DesignUpdater   DesignStatusUpdater
	TaskTransitions TaskTransitioner
}

// Create assembles the supplied sections with the configured stripper
// and persists a nonempty design envelope.
// Decision 43dde650-ea52-497c-b053-f975f2a3938a: required-section
// completeness is enforced by the design review gate, not at create time.
//
// CRITICAL DESIGN NOTE: this handler does NOT auto-transition the
// associated task to design_ready. That post-write side-effect is
// adapter-owned. Each adapter owns whether/how it fires the post-write
// transition. The shared handler stops at
// "design row persisted with valid content", which is the boundary
// validated as cross-mode-shareable without touching gate logic.
func (h *Handler) Create(ctx context.Context, p CreateParams) (*CreateResult, error) {
	if h.Store == nil {
		return nil, fmt.Errorf("store is required: %w", ErrInvalid)
	}
	if p.TaskID == "" {
		return nil, fmt.Errorf("task_id is required: %w", ErrInvalid)
	}
	assembled := AssembleSections(p.Sections, h.Stripper)

	if strings.TrimSpace(assembled) == "" {
		return nil, fmt.Errorf("content is required: %w", ErrInvalid)
	}

	created, err := h.Store.CreateDesign(ctx, StoreCreateParams{
		TaskID:           p.TaskID,
		Author:           p.Author,
		AssembledContent: assembled,
	})
	if err != nil {
		return nil, err
	}
	if created == nil {
		return nil, fmt.Errorf("create_design: store returned nil design")
	}

	return &CreateResult{Design: created, Assembled: assembled}, nil
}

// AssembleSections renders the given section map into the canonical
// XML-tagged envelope. Each section is run through Stripper.Strip
// before tagging; sections that are absent or empty after strip are
// omitted (the subsequent ValidateAssembled call surfaces the
// resulting missing-section error with the canonical message). Section
// order is fixed by CanonicalSections() so the output is deterministic
// regardless of input map iteration order.
//
// This is exported so adapters can call it on update paths or test
// fixtures can assert assembled output exactly. The stripper MAY be
// nil — when nil, AssembleSections behaves as if NoopStripper{} were
// passed (the per-section text is wrapped verbatim after trimming).
// Callers that want explicit "I really mean no stripping" semantics
// should still pass NoopStripper{} for clarity, but nil is a safe
// shorthand the function handles defensively. Note: prior doc said
// stripper MUST be non-nil but the implementation already handled nil;
// the doc was sync'd to match the actual behavior.
//
// The stripper's Cleaned output is adopted UNCONDITIONALLY — the
// stripper is the authority on the cleaned text and may perform
// non-stripping normalization (whitespace collapsing, case folding,
// canonicalization of embedded whitespace) while reporting
// Stripped=false to indicate it didn't remove anything sensitive.
// Note: prior code gated adoption on res.Stripped which would have
// silently discarded the work of a normalizing stripper.
func AssembleSections(sections map[string]string, stripper FramingStripper) string {
	var sb strings.Builder
	for _, key := range CanonicalSections() {
		raw, ok := sections[key]
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		cleaned := raw
		if stripper != nil {
			res := stripper.Strip(raw)
			// Adopt the stripper's Cleaned output unconditionally:
			// the stripper is the authority on the cleaned text.
			// res.Stripped is informational (logging signal) only.
			cleaned = strings.TrimSpace(res.Cleaned)
		}
		if cleaned == "" {
			continue
		}
		sb.WriteString("<" + key + ">\n" + cleaned + "\n</" + key + ">\n\n")
	}
	return strings.TrimSpace(sb.String())
}

// ValidateAssembled checks that the (already-assembled) XML-tagged
// envelope contains every canonical section's open + close tag. Returns
// wrapped ErrInvalid on the first missing section, naming the missing
// section in the error so callers can surface guidance.
//
// Uses the same "missing required section <%s>" prefix so the cloud +
// local error strings are identical and callers can key guidance off
// `strings.Contains(err.Error(), "missing required section")`.
func ValidateAssembled(content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("content is required: %w", ErrInvalid)
	}
	for _, section := range RequiredSections() {
		open := "<" + section + ">"
		close := "</" + section + ">"
		if !strings.Contains(content, open) || !strings.Contains(content, close) {
			return fmt.Errorf("missing required section <%s>: %w", section, ErrInvalid)
		}
	}
	return nil
}
