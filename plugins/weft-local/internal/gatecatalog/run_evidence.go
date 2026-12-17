package gatecatalog

// Run evidence descriptors are shared by validation and generated documentation.
//
// No-change stdout recognition grammar (the marker contract): normalize CRLF to
// LF, leaving lone CR unchanged, then inspect only the final
// NoChangeOutputWindowBytes bytes. A marker is a whole LF-delimited line exactly
// equal to NoChangeOpen or NoChangeClose, with no leading or trailing whitespace.
// Do not trim marker lines: indentation, spaces, tabs, backticks and inline prose
// are ordinary output, not declarations. The first retained line cannot be a
// marker if the window cut through that line. EOF may terminate a marker line.
// Zero markers means no declaration. Otherwise exactly one opening and one closing
// marker are required, in that order, with a newline after the opener and the JSON
// payload between them. Only whitespace may follow the closing marker line.
// Unmatched, repeated, nested or nonterminal blocks are malformed. Beside an
// unchanged tree they fail closed; beside a changed tree they are a correctable
// completion-evidence finding, never accepted as valid evidence.
const (
	NoChangeVersion           = 1
	NoChangePayloadBytes      = 16384
	NoChangeReasonBytes       = 4096
	NoChangeChecksMax         = 32
	NoChangeNameBytes         = 256
	NoChangeResultBytes       = 2048
	NoChangeOutputWindowBytes = 64 * 1024
	NoChangeOpen              = "<weft-no-change>"
	NoChangeClose             = "</weft-no-change>"
	StandaloneVerdictLabel    = "standalone check verdict, not evidence of work"
)

// EvidenceField describes a closed v1 field; zero limits are inapplicable.
type EvidenceField struct {
	Name     string
	Type     string
	Required bool
	MaxBytes int
	MaxItems int
}

func NoChangeFields() []EvidenceField {
	return []EvidenceField{
		{Name: "version", Type: "integer (1)", Required: true},
		{Name: "reason", Type: "nonblank non-placeholder UTF-8 string", Required: true, MaxBytes: NoChangeReasonBytes},
		{Name: "checks", Type: "array (at least one check)", Required: true, MaxItems: NoChangeChecksMax},
	}
}
func NoChangeCheckFields() []EvidenceField {
	return []EvidenceField{
		{Name: "name", Type: "distinct trimmed nonblank non-placeholder UTF-8 string", Required: true, MaxBytes: NoChangeNameBytes},
		{Name: "result", Type: "nonblank non-placeholder UTF-8 string", Required: true, MaxBytes: NoChangeResultBytes},
	}
}
func ProductionEvidenceGates() []string { return []string{Verification, AcceptanceCheck, DocsCurrent} }
