//go:build !unix

package pluginserver

func scriptExecutable(string) bool { return false }
