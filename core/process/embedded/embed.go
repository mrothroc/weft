package embedded

import _ "embed"

//go:embed default.yaml
var DefaultProcessYAML []byte
