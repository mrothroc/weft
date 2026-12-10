package app

// RuntimeProcessName resolves the app-layer default process without coupling it
// to a domain-specific workflow. Empty config lets the process loader choose
// the core fallback or a project-local workflow file.
func RuntimeProcessName(name string) string {
	return name
}
