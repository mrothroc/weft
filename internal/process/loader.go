package process

// This file re-exports the canonical core/process loader for internal use,
// matching the definition.go/statemachine.go alias pattern. The loader
// implementation (4-tier resolution, legacy boolean config-name handling,
// validation) lives in core/process.

import coreprocess "wefthq.dev/weft/core/process"

// ErrPatternNotFound aliases the core sentinel so errors.Is comparisons match
// across both packages (providers returning either package's sentinel are
// interchangeable).
var ErrPatternNotFound = coreprocess.ErrPatternNotFound

// ErrProviderAdvertisedNotServed aliases the core sentinel so errors.Is
// comparisons match across both packages.
var ErrProviderAdvertisedNotServed = coreprocess.ErrProviderAdvertisedNotServed

// Type aliases — consumers in internal/ can continue importing
// "wefthq.dev/weft/internal/process" and get the core types.
type (
	ProcessProvider = coreprocess.ProcessProvider
	PatternProvider = coreprocess.PatternProvider
	LoadOptions     = coreprocess.LoadOptions
)

// Function re-exports.
var (
	NewProcessProviderFromMap = coreprocess.NewProcessProviderFromMap
	NewPatternProviderFromMap = coreprocess.NewPatternProviderFromMap
	Load                      = coreprocess.Load
	LoadWithProvider          = coreprocess.LoadWithProvider
	LoadWithOptions           = coreprocess.LoadWithOptions
	ParseAndValidate          = coreprocess.ParseAndValidate
	UniqueSortedNames         = coreprocess.UniqueSortedNames
)
