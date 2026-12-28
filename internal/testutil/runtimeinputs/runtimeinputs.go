// Package runtimeinputs supplies test fixtures outside internal/testutil with
// the process runtime inputs. Production code receives these inputs through
// composition; test fixtures capture them here, inside the testutil exemption
// that the runtimepath single-owner guard grants.
package runtimeinputs

import "wefthq.dev/weft/internal/worker/runtimepath"

// Capture returns the current process runtime inputs for a test fixture.
func Capture() runtimepath.Inputs { return runtimepath.Capture() }
