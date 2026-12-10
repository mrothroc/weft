// Package freshness is the single, host-neutral declaration of the vocabulary
// the host uses to report how current a running weft binary is: its freshness
// states, the reason codes that qualify a non-current state, the evaluation
// modes that produced the verdict, and the currency scopes an assessment
// established.
//
// # Why one package
//
// Two independent host producers report the same tokens: the MCP daemon's
// stale-binary guard (internal/mcp) and the CLI's plugin/module alignment check
// (internal/cli/plugincheck). Before this package existed each producer spelled
// the values as bare string literals, so two producers could silently agree
// today and drift apart tomorrow. The vocabulary is declared here ONCE and both
// producers import it.
//
// # Bounded context
//
// Host binary freshness — a property of the running executable and the source
// checkout it was built from. It is deliberately NOT a domain concept: no SDLC
// vocabulary (tasks, releases, designs, acceptance criteria, …) may appear in
// this package. It lives under internal/ because both producers are host
// packages that cannot import one another, and it is not in core/ because
// core/ is a separate Go module vendored by out-of-tree plugins.
//
// # Wire values are frozen
//
// Every value below is on the wire: it appears in the daemon_freshness envelope
// attached to each MCP tool response and in the CLI's alignment assessment, and
// operators and scripts read it. Renaming a value is a wire change, not a
// refactor. vocabulary_test.go pins each constant to its literal string so such
// a change fails a test instead of shipping silently.
package freshness
