package types

import (
	"errors"
	"reflect"
	"testing"
)

func TestEncodeDecodeSchemaRoundTrip(t *testing.T) {
	s := NewSchema(
		Column{Name: "id", Type: TypeInt},
		Column{Name: "name", Type: TypeVarchar},
		Column{Name: "active", Type: TypeBool},
	)
	got, err := DecodeSchema(EncodeSchema(s))
	if err != nil {
		t.Fatalf("DecodeSchema: %v", err)
	}
	if !reflect.DeepEqual(got.Columns(), s.Columns()) {
		t.Fatalf("round trip = %+v, want %+v", got.Columns(), s.Columns())
	}
}

func TestDecodeSchemaRejectsCorruption(t *testing.T) {
	valid := EncodeSchema(NewSchema(Column{Name: "id", Type: TypeInt}))

	cases := []struct {
		name string
		data []byte
	}{
		{"too short", []byte{1, 0, 0}},
		{"empty input", nil},
		{"bad version", append([]byte{9}, valid[1:]...)},
		{"zero columns", []byte{1, 0, 0, 0, 0}},
		{"trailing bytes", append(append([]byte{}, valid...), 0xAA)},
		{"truncated name", valid[:len(valid)-1]},
		{"unknown type", []byte{1, 1, 0, 0, 0, 99, 1, 0, 0, 0, 'x'}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeSchema(tc.data); !errors.Is(err, ErrInvalidSchema) {
				t.Fatalf("DecodeSchema(%x) err = %v, want ErrInvalidSchema", tc.data, err)
			}
		})
	}
}
