package routing

// routeAcceptsAction reports whether the supplied action maps to one of the
// Route's declared Verbs. A literal verb match (e.g. action="list" matches
// VerbList) wins; otherwise any non-CRUD action falls under VerbAction.
func routeAcceptsAction(route Route, action string) bool {
	hasAction := false
	for _, v := range route.Verbs {
		if v == VerbAction {
			hasAction = true
		}
		if string(v) == action {
			return true
		}
	}
	// If the Route declared VerbAction, any non-CRUD action is accepted —
	// VerbAction is the escape-hatch for plugin-specific operations.
	if hasAction && !isCRUDLiteral(action) {
		return true
	}
	return false
}

// isCRUDLiteral reports whether the supplied action equals one of the five
// CRUD verb constants. Used to gate the VerbAction escape hatch.
func isCRUDLiteral(action string) bool {
	switch Verb(action) {
	case VerbCreate, VerbList, VerbGet, VerbUpdate, VerbDelete:
		return true
	}
	return false
}
