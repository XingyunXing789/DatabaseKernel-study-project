package types

import (
	"encoding/binary"
	"errors"
	"fmt"
)

var (
	// ErrColumnCountMismatch means the tuple has a different number of
	// values than the schema has columns.
	ErrColumnCountMismatch = errors.New("types: tuple column count does not match schema")
	// ErrTypeMismatch means a value's kind does not match its column type.
	ErrTypeMismatch = errors.New("types: value type does not match column type")
	// ErrTruncatedRecord means the byte slice ends in the middle of a field.
	ErrTruncatedRecord = errors.New("types: record is truncated")
	// ErrTrailingBytes means the byte slice has bytes left after the last column.
	ErrTrailingBytes = errors.New("types: record has trailing bytes")
	// ErrInvalidBool means a BOOL byte was neither 0 nor 1.
	ErrInvalidBool = errors.New("types: invalid bool encoding")
)

// BoolSize is the encoded size of a BOOL value.
const BoolSize = 1

// IntSize is the encoded size of an INT value.
const IntSize = 8

// VarcharLenSize is the encoded size of the VARCHAR length prefix.
const VarcharLenSize = 4

// Tuple is one row: a list of values interpreted through a schema.
//
// Row encoding is a plain concatenation of the columns in schema order:
//
//	INT     -> 8 bytes little-endian two's complement
//	BOOL    -> 1 byte, 0 or 1
//	VARCHAR -> 4-byte little-endian byte length, then that many bytes
//
// There is no null bitmap yet; every value must match its column type.
type Tuple struct {
	values []Value
}

// NewTuple builds a tuple from its values.
func NewTuple(values ...Value) Tuple {
	vals := make([]Value, len(values))
	copy(vals, values)
	return Tuple{values: vals}
}

// Len returns the number of values in the tuple.
func (t Tuple) Len() int {
	return len(t.values)
}

// Values returns a copy of the values.
func (t Tuple) Values() []Value {
	out := make([]Value, len(t.values))
	copy(out, t.values)
	return out
}

// ValueAt returns the i-th value, or an error if i is out of range.
func (t Tuple) ValueAt(i int) (Value, error) {
	if i < 0 || i >= len(t.values) {
		return Value{}, fmt.Errorf("types: value index %d out of range [0, %d)", i, len(t.values))
	}
	return t.values[i], nil
}

// EncodedSize returns how many bytes Encode will produce for t under schema.
func (t Tuple) EncodedSize(schema *Schema) (int, error) {
	if len(t.values) != schema.ColumnCount() {
		return 0, fmt.Errorf("%w: tuple has %d values, schema has %d columns",
			ErrColumnCountMismatch, len(t.values), schema.ColumnCount())
	}
	size := 0
	for i, v := range t.values {
		col := schema.ColumnAt(i)
		switch col.Type {
		case TypeInt:
			if v.kind != KindInt {
				return 0, fmt.Errorf("%w: column %q is INT, got %s", ErrTypeMismatch, col.Name, v.kind)
			}
			size += IntSize
		case TypeBool:
			if v.kind != KindBool {
				return 0, fmt.Errorf("%w: column %q is BOOL, got %s", ErrTypeMismatch, col.Name, v.kind)
			}
			size += BoolSize
		case TypeVarchar:
			if v.kind != KindVarchar {
				return 0, fmt.Errorf("%w: column %q is VARCHAR, got %s", ErrTypeMismatch, col.Name, v.kind)
			}
			size += VarcharLenSize + len(v.s)
		default:
			return 0, fmt.Errorf("%w: column %q has unknown type %s", ErrTypeMismatch, col.Name, col.Type)
		}
	}
	return size, nil
}

// Encode serializes the tuple into a newly allocated byte slice.
func (t Tuple) Encode(schema *Schema) ([]byte, error) {
	size, err := t.EncodedSize(schema)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 0, size)
	for i, v := range t.values {
		switch schema.ColumnAt(i).Type {
		case TypeInt:
			buf = binary.LittleEndian.AppendUint64(buf, uint64(v.i64))
		case TypeBool:
			if v.b {
				buf = append(buf, 1)
			} else {
				buf = append(buf, 0)
			}
		case TypeVarchar:
			buf = binary.LittleEndian.AppendUint32(buf, uint32(len(v.s)))
			buf = append(buf, v.s...)
		}
	}
	return buf, nil
}

// DecodeTuple parses one record produced by Encode back into a Tuple.
// It rejects truncated input, trailing garbage and invalid bool bytes, so a
// corrupted record is never silently accepted.
func DecodeTuple(schema *Schema, data []byte) (Tuple, error) {
	values := make([]Value, 0, schema.ColumnCount())
	pos := 0
	remaining := func(n int) bool { return n >= 0 && len(data)-pos >= n }

	for i := 0; i < schema.ColumnCount(); i++ {
		col := schema.ColumnAt(i)
		switch col.Type {
		case TypeInt:
			if !remaining(IntSize) {
				return Tuple{}, fmt.Errorf("%w: column %q needs %d bytes at offset %d",
					ErrTruncatedRecord, col.Name, IntSize, pos)
			}
			v := int64(binary.LittleEndian.Uint64(data[pos : pos+IntSize]))
			values = append(values, IntValue(v))
			pos += IntSize
		case TypeBool:
			if !remaining(BoolSize) {
				return Tuple{}, fmt.Errorf("%w: column %q needs 1 byte at offset %d",
					ErrTruncatedRecord, col.Name, pos)
			}
			b := data[pos]
			if b != 0 && b != 1 {
				return Tuple{}, fmt.Errorf("%w: column %q has byte %d", ErrInvalidBool, col.Name, b)
			}
			values = append(values, BoolValue(b == 1))
			pos++
		case TypeVarchar:
			if !remaining(VarcharLenSize) {
				return Tuple{}, fmt.Errorf("%w: column %q missing length prefix at offset %d",
					ErrTruncatedRecord, col.Name, pos)
			}
			n := int(binary.LittleEndian.Uint32(data[pos : pos+VarcharLenSize]))
			pos += VarcharLenSize
			if !remaining(n) {
				return Tuple{}, fmt.Errorf("%w: column %q declares %d bytes but only %d remain",
					ErrTruncatedRecord, col.Name, n, len(data)-pos)
			}
			s := string(data[pos : pos+n])
			values = append(values, VarcharValue(s))
			pos += n
		default:
			return Tuple{}, fmt.Errorf("%w: column %q has unknown type %s", ErrTypeMismatch, col.Name, col.Type)
		}
	}
	if pos != len(data) {
		return Tuple{}, fmt.Errorf("%w: %d bytes left after %d columns", ErrTrailingBytes, len(data)-pos, schema.ColumnCount())
	}
	return Tuple{values: values}, nil
}
