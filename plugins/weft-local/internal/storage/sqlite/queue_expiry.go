package sqlite

// normalizedQueueExpiry keeps fixed-width nanoseconds intact and accepts the
// legacy whole-second SQLite datetime encoding. Unknown encodings are not
// authority. All new writes and bound comparison values use timefmt.Format.
func normalizedQueueExpiry(column string) string {
	return `CASE WHEN julianday(` + column + `) IS NULL THEN NULL
 WHEN length(` + column + `)=30 AND substr(` + column + `,20,1)='.' AND substr(` + column + `,30,1)='Z' THEN ` + column + `
 WHEN length(` + column + `)=19 THEN replace(` + column + `,' ','T')||'.000000000Z'
 WHEN length(` + column + `)=20 AND substr(` + column + `,20,1)='Z' THEN substr(` + column + `,1,19)||'.000000000Z'
 ELSE NULL END`
}
