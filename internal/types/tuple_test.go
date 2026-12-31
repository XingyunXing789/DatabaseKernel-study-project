package types

import (
	"bytes"
	"errors"
	"testing"
)

func testSchema() *Schema {
	return NewSchema(
		Column{Name: "id", Type: TypeInt},
		Column{Name: "active", Type: TypeBool},
		Column{Name: "name", Type: TypeVarchar},
	)
}

func TestTupleEncodeDecodeRoundTrip(t *testing.T) {
	schema := testSchema()
	original := NewTuple(IntValue(42), BoolValue(true), VarcharValue("alice"))

	raw, err := original.Encode(schema)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	// 8 (int) + 1 (bool) + 4 (length prefix) + 5 ("alice")
	if len(raw) != 18 {
		t.Fatalf("encoded length = %d, want 18", len(raw))
	}
	size, err := original.EncodedSize(schema)
	if err != nil || size != len(raw) {
		t.Fatalf("EncodedSize = %d (err=%v), want %d", size, err, len(raw))
	}

	decoded, err := DecodeTuple(schema, raw)
	if err != nil {
		t.Fatalf("DecodeTuple: %v", err)
	}
	if decoded.Len() != original.Len() {
		t.Fatalf("decoded len = %d, want %d", decoded.Len(), original.Len())
	}
	for i := 0; i < original.Len(); i++ {
		want, _ := original.ValueAt(i)
		got, _ := decoded.ValueAt(i)
		if !got.Equal(want) {
			t.Fatalf("value %d = %s, want %s", i, got, want)
		}
	}

	again, err := decoded.Encode(schema)
	if err != nil {
		t.Fatalf("re-Encode: %v", err)
	}
	if !bytes.Equal(raw, again) {
		t.Fatalf("re-encoded bytes differ: %x vs %x", again, raw)
	}
}

func TestTupleEncodeEmptyVarchar(t *testing.T) {
	schema := NewSchema(Column{Name: "s", Type: TypeVarchar})
	raw, err := NewTuple(VarcharValue("")).Encode(schema)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if len(raw) != VarcharLenSize {
		t.Fatalf("encoded length = %d, want %d", len(raw), VarcharLenSize)
	}
	decoded, err := DecodeTuple(schema, raw)
	if err != nil {
		t.Fatalf("DecodeTuple: %v", err)
	}
	v, _ := decoded.ValueAt(0)
	s, err := v.AsVarchar()
	if err != nil || s != "" {
		t.Fatalf("decoded string = %q (err=%v), want empty", s, err)
	}
}

func TestTupleEncodeRejectsCountAndTypeMismatch(t *testing.T) {
	schema := testSchema()

	_, err := NewTuple(IntValue(1)).Encode(schema)
	if !errors.Is(err, ErrColumnCountMismatch) {
		t.Fatalf("too few values: err = %v, want ErrColumnCountMismatch", err)
	}

	_, err = NewTuple(VarcharValue("x"), BoolValue(true), VarcharValue("a")).Encode(schema)
	if !errors.Is(err, ErrTypeMismatch) {
		t.Fatalf("wrong kind: err = %v, want ErrTypeMismatch", err)
	}

	_, err = NewTuple(IntValue(1), BoolValue(true), Value{}).Encode(schema)
	if !errors.Is(err, ErrTypeMismatch) {
		t.Fatalf("invalid value: err = %v, want ErrTypeMismatch", err)
	}
}

func TestDecodeTupleRejectsCorruptRecords(t *testing.T) {
	schema := testSchema()
	raw, err := NewTuple(IntValue(7), BoolValue(false), VarcharValue("bob")).Encode(schema)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	if _, err := DecodeTuple(schema, raw[:len(raw)-1]); !errors.Is(err, ErrTruncatedRecord) {
		t.Fatalf("truncated record: err = %v, want ErrTruncatedRecord", err)
	}
	if _, err := DecodeTuple(schema, append(append([]byte{}, raw...), 0xFF)); !errors.Is(err, ErrTrailingBytes) {
		t.Fatalf("trailing byte: err = %v, want ErrTrailingBytes", err)
	}

	// Flip the bool byte (offset 8) to an invalid value.
	badBool := append([]byte{}, raw...)
	badBool[IntSize] = 2
	if _, err := DecodeTuple(schema, badBool); !errors.Is(err, ErrInvalidBool) {
		t.Fatalf("bad bool: err = %v, want ErrInvalidBool", err)
	}

	// A declared varchar length longer than the remaining bytes.
	badLen := append([]byte{}, raw[:IntSize+BoolSize]...)
	badLen = append(badLen, 0xFF, 0xFF, 0xFF, 0x7F, 'a')
	if _, err := DecodeTuple(schema, badLen); !errors.Is(err, ErrTruncatedRecord) {
		t.Fatalf("oversized varchar length: err = %v, want ErrTruncatedRecord", err)
	}
}

func TestSchemaLookupAndValueAccessors(t *testing.T) {
	schema := testSchema()
	if schema.ColumnCount() != 3 {
		t.Fatalf("ColumnCount = %d, want 3", schema.ColumnCount())
	}
	if i, ok := schema.IndexOf("name"); !ok || i != 2 {
		t.Fatalf("IndexOf(name) = %d, %v; want 2, true", i, ok)
	}
	if _, ok := schema.IndexOf("missing"); ok {
		t.Fatalf("IndexOf(missing) should fail")
	}
	cols := schema.Columns()
	cols[0].Name = "changed"
	if schema.ColumnAt(0).Name != "id" {
		t.Fatalf("Columns returned a slice aliasing the schema")
	}

	v := IntValue(5)
	if got, err := v.AsInt(); err != nil || got != 5 {
		t.Fatalf("AsInt = %d, %v; want 5, nil", got, err)
	}
	if _, err := v.AsVarchar(); err == nil {
		t.Fatalf("AsVarchar on an int should fail")
	}
	if !IntValue(3).Equal(IntValue(3)) || IntValue(3).Equal(IntValue(4)) {
		t.Fatalf("Equal on ints is wrong")
	}
	if IntValue(3).Equal(VarcharValue("3")) {
		t.Fatalf("Equal across kinds should be false")
	}

	defer func() {
		if recover() == nil {
			t.Fatalf("ColumnAt out of range should panic")
		}
	}()
	_ = schema.ColumnAt(3)
}
