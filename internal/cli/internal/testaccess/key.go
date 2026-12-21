// Package testaccess limits fixture entry points to tests in the CLI subtree.
package testaccess

type Key struct{ valid bool }

func New() Key { return Key{valid: true} }

func (k Key) Require() {
	if !k.valid {
		panic("CLI fixture requires a test key")
	}
}
