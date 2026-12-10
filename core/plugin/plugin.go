// Package plugin defines the domain-neutral plugin protocol surface shared by
// the host and plugin binaries: the manifest schema, wire types (Request,
// Response, Message, the init/shutdown envelopes), the Transport interface,
// config snapshots, discovery, and validation helpers. It carries no domain
// vocabulary.
//
// Plugin lifecycle management (process supervision, handshake, stdio/http
// transports, the component router, and the tool/plugin registries) lives in
// the host-side internal/plugin package. core/plugin intentionally holds only
// the shared protocol contract so it stays free of host-implementation and
// plugin-implementation dependencies.
package plugin
