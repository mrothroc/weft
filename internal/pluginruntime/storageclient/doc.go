// Package storageclient holds generic protocol-mediated storage-client plumbing.
// It contains NO SDLC vocabulary and NO plugins/weft-local types: it speaks only
// the neutral host plugin transport protocol (component="storage") and returns
// core/apperrors neutral sentinels. SDLC-typed storage adapters compose this client.
package storageclient
