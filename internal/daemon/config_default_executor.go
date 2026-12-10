package daemon

import "fmt"

// ValidateDefaultExecutor checks membership after executor definitions and
// enabled_executors have been resolved. Dispatch uses this narrow check without
// imposing full startup validation on a live configuration read.
func (c *Config) ValidateDefaultExecutor() error {
	if c.DefaultExecutor != "" && !hasExecutor(c, c.DefaultExecutor) {
		return fmt.Errorf("default_executor %q does not name a configured executor", c.DefaultExecutor)
	}
	return nil
}
