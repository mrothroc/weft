package embedded

import _ "embed"

//go:embed default.yaml
var DefaultProcessYAML []byte

// This package keeps test fixtures and internal fallbacks local to internal/.
// The simple-pipeline workflow is owned canonically by
// plugins/weft-local/workflows (read via workflows.MustRead("simple-pipeline"));
// the former stale host copy here was removed to keep a single source of truth.
var _ = DefaultProcessYAML
