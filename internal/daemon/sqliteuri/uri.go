// Package sqliteuri encodes native database paths without creating URI authorities.
package sqliteuri

import (
	"net/url"
	"path/filepath"
	"strings"
)

// File escapes a native path and preserves the caller's raw SQLite query.
func File(path, query string) string {
	slashPath := filepath.ToSlash(path)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	return (&url.URL{Scheme: "file", Path: slashPath, RawQuery: query}).String()
}
