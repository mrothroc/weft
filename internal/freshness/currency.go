package freshness

// CurrencyScope is the machine discriminator reporting what an assessment
// actually established — as opposed to relabelling the evaluation mode. A
// refusal established nothing, including a distribution refusal. The set is
// closed.
type CurrencyScope string

const (
	// CurrencyNotAssessed means the assessment established no currency: any
	// refusal, and any disabled check.
	CurrencyNotAssessed CurrencyScope = "not_assessed"

	// CurrencySourceRevision means currency against a specific source revision
	// was established in source mode.
	CurrencySourceRevision CurrencyScope = "source_revision"

	// CurrencyImageIdentity means only image identity was established (the
	// binary was not replaced). It does NOT mean the binary contains the
	// current source; published host binaries track release tags, not the main
	// branch.
	CurrencyImageIdentity CurrencyScope = "image_identity"
)

// AllCurrencyScopes returns the canonical, ordered list of every
// CurrencyScope. The returned slice is a fresh allocation each call so callers
// may safely mutate it.
func AllCurrencyScopes() []CurrencyScope {
	return []CurrencyScope{CurrencyNotAssessed, CurrencySourceRevision, CurrencyImageIdentity}
}
