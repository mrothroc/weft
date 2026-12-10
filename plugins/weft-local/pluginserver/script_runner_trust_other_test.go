//go:build !unix

package pluginserver

// fakeOwnerSys yields no ownership evidence off unix; the gate fails closed.
func fakeOwnerSys(int) any { return nil }
