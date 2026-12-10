// Package dispatch owns host daemon dispatch orchestration and its neutral
// queue, lifecycle, session, workspace and liveness contracts. Plugins own
// domain policy and persistence; this package owns no SDLC or plugin-domain
// concepts. Transport adapters consume these contracts without defining them.
package dispatch
