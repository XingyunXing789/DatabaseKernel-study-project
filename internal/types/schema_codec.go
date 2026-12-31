package types

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrInvalidSchema means an encoded schema is malformed.
var ErrInvalidSchema = errors.New("types: invalid encoded schema")

// schemaCodecVersion is the format version written as the first byte.
const schemaCodecVersion = 1

// EncodeSchema serializes a schema so it can be stored on disk (for example
// inside the catalog page).
//
// Layout (little-endian):
//
//	version  1 byte  (1)
//	numCols  4 bytes
//	per column:
//	  type     1 byte
//	  nameLen  4 bytes
//	  name     nameLen bytes (UTF-8)
func EncodeSchema(s *Schema) []byte {
	buf := make([]byte, 0, 5+s.ColumnCount()*9)
	buf = append(buf, schemaCodecVersion)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(s.ColumnCount()))
	for _, c := range s.columns {
		buf = append(buf, byte(c.Type))
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(c.Name)))
		buf = append(buf, c.Name...)
	}
	return buf
}

// DecodeSchema parses bytes produced by EncodeSchema. It rejects trailing
// bytes, unknown types and empty column lists, so a corrupted catalog entry
// fails loudly instead of producing a half-valid table.
func DecodeSchema(data []byte) (*Schema, error) {
	if len(data) < 5 {
		return nil, fmt.Errorf("%w: need at least 5 bytes, got %d", ErrInvalidSchema, len(data))
	}
	if data[0] != schemaCodecVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrInvalidSchema, data[0])
	}
	numCols := int(binary.LittleEndian.Uint32(data[1:5]))
	pos := 5
	if numCols <= 0 {
		return nil, fmt.Errorf("%w: schema has %d columns", ErrInvalidSchema, numCols)
	}
	cols := make([]Column, 0, numCols)
	for i := 0; i < numCols; i++ {
		if len(data)-pos < 5 {
			return nil, fmt.Errorf("%w: column %d header truncated at offset %d", ErrInvalidSchema, i, pos)
		}
		typ := ColumnType(data[pos])
		if typ != TypeInt && typ != TypeBool && typ != TypeVarchar {
			return nil, fmt.Errorf("%w: column %d has unknown type %d", ErrInvalidSchema, i, typ)
		}
		nameLen := int(binary.LittleEndian.Uint32(data[pos+1 : pos+5]))
		pos += 5
		if nameLen < 0 || len(data)-pos < nameLen {
			return nil, fmt.Errorf("%w: column %d name needs %d bytes at offset %d", ErrInvalidSchema, i, nameLen, pos)
		}
		cols = append(cols, Column{Name: string(data[pos : pos+nameLen]), Type: typ})
		pos += nameLen
	}
	if pos != len(data) {
		return nil, fmt.Errorf("%w: %d trailing bytes", ErrInvalidSchema, len(data)-pos)
	}
	return &Schema{columns: cols}, nil
}
