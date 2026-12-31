// Package types defines the row type system: column types, schema, values
// and the tuple encoding that turns one row into the bytes stored inside a
// table page.
package types

import "fmt"

// ColumnType is the type of a single column.
type ColumnType uint8

const (
	// TypeInt is a signed 64-bit integer.
	TypeInt ColumnType = iota + 1
	// TypeBool is a boolean.
	TypeBool
	// TypeVarchar is a variable-length UTF-8 string.
	TypeVarchar
)

// String returns the SQL-ish name of the type.
func (t ColumnType) String() string {
	switch t {
	case TypeInt:
		return "INT"
	case TypeBool:
		return "BOOL"
	case TypeVarchar:
		return "VARCHAR"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", uint8(t))
	}
}

// Column describes one column: its name and its type.
type Column struct {
	Name string
	Type ColumnType
}

// Schema is the ordered list of columns of one table.
type Schema struct {
	columns []Column
}

// NewSchema builds a schema from its columns.
func NewSchema(columns ...Column) *Schema {
	cols := make([]Column, len(columns))
	copy(cols, columns)
	return &Schema{columns: cols}
}

// ColumnCount returns the number of columns.
func (s *Schema) ColumnCount() int {
	return len(s.columns)
}

// Columns returns a copy of the column list.
func (s *Schema) Columns() []Column {
	out := make([]Column, len(s.columns))
	copy(out, s.columns)
	return out
}

// ColumnAt returns the i-th column. It panics when i is out of range,
// because an out-of-range index is a programmer error, not a runtime
// condition callers are expected to handle.
func (s *Schema) ColumnAt(i int) Column {
	if i < 0 || i >= len(s.columns) {
		panic(fmt.Sprintf("types: column index %d out of range [0, %d)", i, len(s.columns)))
	}
	return s.columns[i]
}

// IndexOf returns the index of the first column with the given name.
func (s *Schema) IndexOf(name string) (int, bool) {
	for i, c := range s.columns {
		if c.Name == name {
			return i, true
		}
	}
	return -1, false
}
