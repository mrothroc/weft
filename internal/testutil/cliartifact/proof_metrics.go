package cliartifact

import "sync/atomic"

// Counters observe the actual owner boundaries, never replace a compiler/probe.
var proofMetrics struct {
	sourceHashes, attests, lists, sidecars, compiles             atomic.Int64
	sourceHints, sourceHintNanos                                 atomic.Int64
	keyWaits, keyWaitNanos, compileWaitNanos, compileHoldNanos   atomic.Int64
	sourceValidations, sourceRosters, sourceComparisons          atomic.Int64
	fileHashes, fileHashBytes, fileComparisons, fileCompareBytes atomic.Int64
}
