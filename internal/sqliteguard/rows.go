package sqliteguard

import (
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"sync"
)

// checkedRows preserves the driver's optional metadata and closes the read
// transaction together with its cursor, including cancellation and empty reads.
type checkedRows struct {
	driver.Rows
	finish func() error
	once   sync.Once
	err    error
}

func (r *checkedRows) Close() error {
	r.once.Do(func() { r.err = errors.Join(MapError(r.Rows.Close()), r.finish()) })
	return r.err
}
func (r *checkedRows) Next(v []driver.Value) error { return MapError(r.Rows.Next(v)) }
func (r *checkedRows) ColumnTypeDatabaseTypeName(i int) string {
	if m, ok := r.Rows.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return m.ColumnTypeDatabaseTypeName(i)
	}
	return ""
}
func (r *checkedRows) ColumnTypeLength(i int) (int64, bool) {
	if m, ok := r.Rows.(driver.RowsColumnTypeLength); ok {
		return m.ColumnTypeLength(i)
	}
	return 0, false
}
func (r *checkedRows) ColumnTypeNullable(i int) (bool, bool) {
	if m, ok := r.Rows.(driver.RowsColumnTypeNullable); ok {
		return m.ColumnTypeNullable(i)
	}
	return false, false
}
func (r *checkedRows) ColumnTypePrecisionScale(i int) (int64, int64, bool) {
	if m, ok := r.Rows.(driver.RowsColumnTypePrecisionScale); ok {
		return m.ColumnTypePrecisionScale(i)
	}
	return 0, 0, false
}
func (r *checkedRows) ColumnTypeScanType(i int) reflect.Type {
	if m, ok := r.Rows.(driver.RowsColumnTypeScanType); ok {
		return m.ColumnTypeScanType(i)
	}
	return reflect.TypeFor[any]()
}
func (r *checkedRows) HasNextResultSet() bool {
	if m, ok := r.Rows.(driver.RowsNextResultSet); ok {
		return m.HasNextResultSet()
	}
	return false
}
func (r *checkedRows) NextResultSet() error {
	if m, ok := r.Rows.(driver.RowsNextResultSet); ok {
		return MapError(m.NextResultSet())
	}
	return io.EOF
}
