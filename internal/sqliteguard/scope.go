package sqliteguard

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"math"
	"slices"
	"strconv"
	"strings"
)

// FingerprintScope streams the native owner's fixed scope on the supplied
// snapshot or reserved writer. Selection originates in owner code, never the
// administrative channel. It opens no connection and retains no row buffers.
// Transport/checkpoint bookkeeping is excluded only by the owner's selection.
func FingerprintScope(ctx context.Context, q ownerQuery, tables []string) (out struct{ SchemaDigest, LogicalDigest string }, err error) {
	if len(tables) == 0 {
		return out, ErrConflict
	}
	tables = append([]string{}, tables...)
	slices.Sort(tables)
	schemaHash, logicalHash := sha256.New(), sha256.New()
	fingerprintFrame(schemaHash, 'v', []byte("owner-scope-v1"))
	fingerprintFrame(logicalHash, 'v', []byte("owner-scope-v1"))
	for i, table := range tables {
		if !identifier(table) || i > 0 && tables[i-1] == table {
			return out, ErrConflict
		}
		definition, columns, e := snapshotColumns(ctx, q, table)
		if e != nil {
			return out, e
		}
		header, e := json.Marshal(struct {
			Table, Definition string
			Columns           []string
		}{table, definition, columns})
		if e != nil {
			return out, e
		}
		fingerprintFrame(schemaHash, 't', header)
		fingerprintFrame(logicalHash, 't', header)
		rows, e := q.QueryContext(OwnerReadContext(ctx), "SELECT "+strings.Join(columns, ",")+" FROM "+table+" ORDER BY rowid")
		if e != nil {
			return out, e
		}
		for rows.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range dest {
				dest[i] = &values[i]
			}
			if e = rows.Scan(dest...); e != nil {
				break
			}
			fingerprintFrame(logicalHash, 'r', nil)
			for _, value := range values {
				if e = fingerprintValue(logicalHash, value); e != nil {
					break
				}
			}
			if e != nil {
				break
			}
		}
		if e = errors.Join(e, rows.Err(), rows.Close()); e != nil {
			return out, e
		}
	}
	out.SchemaDigest = hex.EncodeToString(schemaHash.Sum(nil))
	out.LogicalDigest = hex.EncodeToString(logicalHash.Sum(nil))
	return out, nil
}
func fingerprintFrame(h hash.Hash, kind byte, data []byte) {
	var header [9]byte
	header[0] = kind
	binary.BigEndian.PutUint64(header[1:], uint64(len(data)))
	// hash.Hash.Write is specified never to return an error.
	_, _ = h.Write(header[:])
	_, _ = h.Write(data)
}
func fingerprintValue(h hash.Hash, v any) error {
	switch value := v.(type) {
	case nil:
		fingerprintFrame(h, 'n', nil)
	case string:
		fingerprintFrame(h, 's', []byte(value))
	case []byte:
		fingerprintFrame(h, 'x', value)
	case int64:
		fingerprintFrame(h, 'i', strconv.AppendInt(nil, value, 10))
	case float64:
		var bits [8]byte
		binary.BigEndian.PutUint64(bits[:], math.Float64bits(value))
		fingerprintFrame(h, 'f', bits[:])
	case bool:
		if value {
			fingerprintFrame(h, 'b', []byte{1})
		} else {
			fingerprintFrame(h, 'b', []byte{0})
		}
	default:
		return ErrConflict
	}
	return nil
}
