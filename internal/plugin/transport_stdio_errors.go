package plugin

import "errors"

// ErrStartupTimeout is returned when the plugin binary does not start within the deadline.
var ErrStartupTimeout = errors.New("startup_timeout: plugin did not start within deadline")

// ErrHandshakeTimeout is returned when the plugin does not respond to the init message within the deadline.
var ErrHandshakeTimeout = errors.New("handshake_timeout: plugin did not respond to init within deadline")

// ErrVersionMismatch is returned when the plugin's protocol version is incompatible with the host.
var ErrVersionMismatch = errors.New("version_mismatch: plugin protocol version incompatible")

// ErrPluginEOF is returned when the plugin process closes stdout unexpectedly.
var ErrPluginEOF = errors.New("plugin_eof: plugin process closed stdout unexpectedly")
