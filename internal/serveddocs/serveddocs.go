// Package serveddocs defines how an embedded served doc is derived from its
// canonical docs/ source. The generator and the sync test both call Render.
package serveddocs

import (
	"bytes"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"wefthq.dev/weft/internal/markdownlinks"
)

var escapeParentheses = strings.NewReplacer("(", "%28", ")", "%29")

var regionMarker = regexp.MustCompile(`^<!-- /?weft:generated id=[A-Za-z0-9][A-Za-z0-9._-]* -->$`)

// Render drops generated region markers and keeps relative paths pointing to
// their canonical destinations when the body moves to servedPath.
func Render(canonical []byte, sourcePath, servedPath string) ([]byte, error) {
	sourceDir, err := filepath.Abs(filepath.Dir(sourcePath))
	if err != nil {
		return nil, err
	}
	servedDir, err := filepath.Abs(filepath.Dir(servedPath))
	if err != nil {
		return nil, err
	}

	doc := markdownlinks.Scan(canonical)
	sort.Slice(doc.Links, func(i, j int) bool { return doc.Links[i].Start < doc.Links[j].Start })

	var rebased bytes.Buffer
	offset := 0
	for _, link := range doc.Links {
		// Repeated references share one destination in their definition.
		if link.Start < offset || strings.HasPrefix(link.Target, "/") {
			continue
		}
		dest, err := url.Parse(link.Target)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: parse destination: %w", sourcePath, link.Line, err)
		}
		if dest.Scheme != "" || dest.Path == "" {
			continue
		}
		target := filepath.Join(sourceDir, filepath.FromSlash(dest.Path))
		relative, err := filepath.Rel(servedDir, target)
		if err != nil {
			return nil, err
		}
		trailingSlash := strings.HasSuffix(dest.Path, "/")
		dest.Path, dest.RawPath = filepath.ToSlash(relative), ""
		if trailingSlash {
			dest.Path += "/"
		}
		dest.RawPath = escapeParentheses.Replace(dest.EscapedPath())
		rebased.Write(canonical[offset:link.Start])
		rebased.WriteString(dest.String())
		offset = link.End
	}
	rebased.Write(canonical[offset:])

	var out bytes.Buffer
	for line := range bytes.SplitAfterSeq(rebased.Bytes(), []byte("\n")) {
		if !regionMarker.Match(bytes.TrimSpace(line)) {
			out.Write(line)
		}
	}
	return out.Bytes(), nil
}
