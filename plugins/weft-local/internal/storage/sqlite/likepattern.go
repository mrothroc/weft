package sqlite

import "strings"

// likePatternEscaper escapes the backslash escape character first, then the
// LIKE wildcards % and _, so caller-supplied text matches literally under a
// `LIKE ? ESCAPE '\'` clause. Built once; strings.Replacer is concurrency-safe.
var likePatternEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// escapeLikePattern escapes s so it is treated as a literal substring inside a
// LIKE pattern using `ESCAPE '\'`.
func escapeLikePattern(s string) string {
	return likePatternEscaper.Replace(s)
}
