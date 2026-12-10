package mcp

import "context"

// TokenFunc returns a valid auth token for an authenticated remote
// operation. It is a neutral accessor type: the host supplies the closure
// (typically wrapping the active auth client) and a plugin-side caller
// consumes it. The host holds no knowledge of how the token is later
// applied to a wire request — that assembly is owned plugin-side.
type TokenFunc func(ctx context.Context) (string, error)

// TenantFunc returns the tenant ID for an authenticated remote operation.
// Like TokenFunc it is a neutral accessor type the host populates and a
// plugin consumes.
type TenantFunc func(ctx context.Context) (string, error)
