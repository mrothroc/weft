// Core owns no domain, so SDLC hierarchy and ceremony words must not appear in
// core/ Go comments, strings, or identifiers. Terms such as epic, journey,
// sprint, backlog, scrum, standup, kanban, and user story belong to plugins that
// implement SDLC behavior, not to the neutral runner contract.
//
// This vocabulary is CORE-ONLY and deliberately does NOT live in
// tools/lintvocab. The shared lintvocab package is also consumed by
// tools/lint-docs-vocab, and the committed docs legitimately describe SDLC
// because the bundled weft-local plugin implements SDLC.
//
// The sprint token is case-sensitive lowercase with a trailing word boundary to
// avoid colliding with Go's fmt.Sprint/fmt.Sprintf/fmt.Sprintln. RE2 has no
// lookbehind, so we cannot exclude fmt.Sprint any other way; lowercase is the
// dominant leak form and a capitalized SDLC leak almost always trips
// lint-core-purity or carries a companion SDLC token.
package main

import (
	"regexp"

	"wefthq.dev/weft/tools/lintvocab"
)

// sdlcTerms is the SDLC-domain vocabulary forbidden in core/. It is a
// package-level var so the regexes compile exactly once at init (this list is
// consulted for every .go file under core/ on each scan); mirrors the
// package-level lintvocab.backendTerms. The compiled regex pointers are shared
// and safe for concurrent read. See the package/file doc above for why this
// list is core-only and why `sprint` is case-sensitive.
var sdlcTerms = []lintvocab.Term{
	{Name: "epic", Re: regexp.MustCompile(`(?i)\bepics?\b`), Why: "SDLC epic (issue hierarchy)"},
	{Name: "journey", Re: regexp.MustCompile(`(?i)\bjourneys?\b`), Why: "SDLC user journey"},
	// Case-sensitive lowercase + trailing boundary: matches SDLC "sprint"/"sprints"
	// but NOT fmt.Sprint/Sprintf/Sprintln (all capitalized, and Sprintf/Sprintln have
	// no trailing boundary after "sprint"). RE2 has no lookbehind to exclude fmt.Sprint.
	{Name: "sprint", Re: regexp.MustCompile(`\bsprints?\b`), Why: "SDLC sprint (iteration)"},
	{Name: "backlog", Re: regexp.MustCompile(`(?i)\bbacklogs?\b`), Why: "SDLC backlog"},
	{Name: "scrum", Re: regexp.MustCompile(`(?i)\bscrums?\b`), Why: "SDLC scrum ceremony"},
	{Name: "standup", Re: regexp.MustCompile(`(?i)\bstand-?ups?\b`), Why: "SDLC standup ceremony"},
	{Name: "kanban", Re: regexp.MustCompile(`(?i)\bkanban\b`), Why: "SDLC kanban board"},
	{Name: "user story", Re: regexp.MustCompile(`(?i)\buser[ -]stor(?:y|ies)\b`), Why: "SDLC user story"},
}
