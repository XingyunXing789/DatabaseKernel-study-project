package types

import "fmt"

// ValueKind identifies which field of a Value is in use.
type ValueKind uint8

const (
	// KindInvalid is the zero value: a Value that holds nothing.
	KindInvalid ValueKind = iota
	// KindInt holds a 64-bit signed integer.
	KindInt
	// KindBool holds a boolean.
	KindBool
	// KindVarchar holds a string.
	KindVarchar
)

// Value is a tagged union holding one column value. Only the field that
// matches the kind is meaningful.
type Value struct {
	kind ValueKind
	i64  int64
	b    bool
	s    string
}

// IntValue builds an integer value.
func IntValue(v int64) Value {
	return Value{kind: KindInt, i64: v}
}

// BoolValue builds a boolean value.
func BoolValue(v bool) Value {
	return Value{kind: KindBool, b: v}
}

// VarcharValue builds a string value.
func VarcharValue(s string) Value {
	return Value{kind: KindVarchar, s: s}
}

// Kind returns the kind of the value.
func (v Value) Kind() ValueKind {
	return v.kind
}

// AsInt returns the integer payload, or an error if the value is not an int.
func (v Value) AsInt() (int64, error) {
	if v.kind != KindInt {
		return 0, fmt.Errorf("types: value is %s, not INT", v.kind)
	}
	return v.i64, nil
}

// AsBool returns the boolean payload, or an error if the value is not a bool.
func (v Value) AsBool() (bool, error) {
	if v.kind != KindBool {
		return false, fmt.Errorf("types: value is %s, not BOOL", v.kind)
	}
	return v.b, nil
}

// AsVarchar returns the string payload, or an error if the value is not a string.
func (v Value) AsVarchar() (string, error) {
	if v.kind != KindVarchar {
		return "", fmt.Errorf("types: value is %s, not VARCHAR", v.kind)
	}
	return v.s, nil
}

// Equal reports whether two values have the same kind and payload.
func (v Value) Equal(other Value) bool {
	if v.kind != other.kind {
		return false
	}
	switch v.kind {
	case KindInt:
		return v.i64 == other.i64
	case KindBool:
		return v.b == other.b
	case KindVarchar:
		return v.s == other.s
	default:
		return true
	}
}

// String renders the value for debugging and error messages.
func (v Value) String() string {
	switch v.kind {
	case KindInt:
		return fmt.Sprintf("%d", v.i64)
	case KindBool:
		return fmt.Sprintf("%t", v.b)
	case KindVarchar:
		return fmt.Sprintf("%q", v.s)
	default:
		return "<invalid>"
	}
}

// String returns the name of the kind.
func (k ValueKind) String() string {
	switch k {
	case KindInt:
		return "INT"
	case KindBool:
		return "BOOL"
	case KindVarchar:
		return "VARCHAR"
	default:
		return "INVALID"
	}
}
