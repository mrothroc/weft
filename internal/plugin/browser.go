package plugin

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"

	"github.com/mattn/go-isatty"
)

var isLoginTerminal = func() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd())
}

// validateBrowserURL rejects anything that is not a plain http/https URL before
// it is handed to a platform "open" command. The login URL originates from the
// auth plugin (a separate process); validating the scheme here prevents a
// compromised or buggy plugin from coercing the host into opening file://,
// javascript:, or other non-web schemes — or smuggling an opener flag through a
// leading-dash "URL". Defense in depth on top of the plugin handshake.
func validateBrowserURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid login URL: %w", err)
	}
	switch parsed.Scheme {
	case "http", "https":
	default:
		return fmt.Errorf("refusing to open login URL with non-web scheme %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("refusing to open login URL with no host")
	}
	return nil
}

var openLoginBrowser = func(rawURL string) error {
	if err := validateBrowserURL(rawURL); err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "linux":
		cmd = exec.Command("xdg-open", rawURL)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "", rawURL)
	default:
		return fmt.Errorf("unsupported platform %q", runtime.GOOS)
	}
	return cmd.Run()
}
