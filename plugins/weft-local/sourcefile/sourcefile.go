package sourcefile

// File is the canonical plugin-local source-file DTO.
//
// codegate.CodeFile, reviewadapter.CodeFile, and codereviewwire.File alias to
// it. The json tags are the live gate-protocol wire contract:
// codegate.CodeInput is JSON-decoded by gateprovider.JSONGateSpec registrations
// in plugins/weft-local/internal/runtimeinit.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}
