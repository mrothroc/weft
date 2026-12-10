// Package m0inventory adapts native source observations for explicit operator
// maintenance. It owns no tables, starts no sessions and grants no write or
// execution authority. The coordinator retains cohort barriers and the shared
// file's writer reservation before using these observations for a fence handoff.
package m0inventory
