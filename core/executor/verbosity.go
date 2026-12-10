package executor

// Verbosity controls how much executor output is displayed or returned.
//
// Default: show stderr (progress, warnings, errors), hide stdout (noisy executor transcripts).
// Verbose: show both stderr and stdout.
// Quiet: suppress stderr too (errors only via structured results).
type Verbosity int

const (
	// VerbosityDefault shows stderr only (progress/warnings/errors).
	// Stdout (executor transcripts) is captured but not displayed.
	VerbosityDefault Verbosity = iota

	// VerbosityVerbose shows both stderr and stdout.
	VerbosityVerbose

	// VerbosityQuiet suppresses stderr too. Only structured results
	// (completion/failure events) are reported.
	VerbosityQuiet
)

// String returns a human-readable representation of the verbosity level.
func (v Verbosity) String() string {
	switch v {
	case VerbosityDefault:
		return "default"
	case VerbosityVerbose:
		return "verbose"
	case VerbosityQuiet:
		return "quiet"
	default:
		return "unknown"
	}
}

// ParseVerbosity converts a string to a Verbosity level.
// Returns VerbosityDefault for unrecognized values.
func ParseVerbosity(s string) Verbosity {
	switch s {
	case "verbose":
		return VerbosityVerbose
	case "quiet":
		return VerbosityQuiet
	default:
		return VerbosityDefault
	}
}
