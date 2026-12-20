// Package gate provides the gate contracts and result aggregation used for
// pipeline reliability. Gates verify stage outputs against typed contracts;
// callers evaluate bound gates and fold per-gate outcomes through
// RunResult.Merge.
package gate
