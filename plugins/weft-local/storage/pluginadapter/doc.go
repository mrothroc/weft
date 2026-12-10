// Package pluginadapter contains transitional adapters from the plugin
// component protocol back to the legacy host storage interfaces.
//
// Deprecated: this package is kept only as a storage/sync/work-session
// bridge while entity callers migrate to core/entity providers. A later
// change removes the domain-shaped storage shim after the remaining host
// callers leave the legacy service/storage path.
package pluginadapter
