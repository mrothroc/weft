package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

type SchemaError struct{ Object string }

func (e *SchemaError) Error() string { return "incompatible owner migration schema: " + e.Object }

type schemaConnection interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

var optionalCreate = regexp.MustCompile(`(?i)^CREATE\s+(TABLE|INDEX|TRIGGER)\s+IF\s+NOT\s+EXISTS\s+`)

func normalizedDDL(s string) string {
	s = optionalCreate.ReplaceAllString(strings.TrimSpace(s), "CREATE $1 ")
	var b strings.Builder
	var quote rune
	for _, r := range strings.TrimSuffix(s, ";") {
		if quote != 0 {
			b.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' || r == '`' {
			quote = r
			b.WriteRune(r)
			continue
		}
		if !unicode.IsSpace(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// EnsureDefinition compares the complete owner declaration before repairing a
// missing object. Literal contents are preserved during normalization.
func EnsureDefinition(ctx context.Context, q schemaConnection, ddl string, install bool) error {
	fields := strings.Fields(optionalCreate.ReplaceAllString(strings.TrimSpace(ddl), "CREATE $1 "))
	if len(fields) < 3 {
		return &SchemaError{Object: "declaration"}
	}
	kind, name := strings.ToLower(fields[1]), strings.Trim(fields[2], `"`)
	var actual string
	err := q.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type=? AND name=?`, kind, name).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		if !install {
			return &SchemaError{Object: name}
		}
		_, err = q.ExecContext(ctx, ddl)
		return err
	}
	if err != nil {
		return err
	}
	if normalizedDDL(actual) != normalizedDDL(ddl) {
		return &SchemaError{Object: name}
	}
	return nil
}
func EnsureTables(ctx context.Context, q schemaConnection, ddl string, install bool) error {
	for _, statement := range strings.Split(ddl, ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if err := EnsureDefinition(ctx, q, statement, install); err != nil {
			return fmt.Errorf("owner schema: %w", err)
		}
	}
	return nil
}
