package executor

import (
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// Expression is a scalar expression evaluated against one tuple. Expressions
// are pure: evaluating the same expression twice on the same tuple gives the
// same result and mutates nothing.
type Expression interface {
	// Eval returns the value of the expression for tuple.
	Eval(tuple types.Tuple) (types.Value, error)
}

// ColumnRef reads one column of the input tuple by index.
type ColumnRef struct {
	Index int
}

// Eval implements Expression.
func (c ColumnRef) Eval(tuple types.Tuple) (types.Value, error) {
	return tuple.ValueAt(c.Index)
}

// Constant wraps a literal value.
type Constant struct {
	Value types.Value
}

// Eval implements Expression.
func (c Constant) Eval(types.Tuple) (types.Value, error) {
	return c.Value, nil
}

// CompareOp is a binary comparison. All six SQL comparison operators are
// supported for INT and VARCHAR; BOOL supports equality only.
type CompareOp uint8

const (
	// OpEqual is "=".
	OpEqual CompareOp = iota
	// OpNotEqual is "!=".
	OpNotEqual
	// OpLess is "<".
	OpLess
	// OpLessEqual is "<=".
	OpLessEqual
	// OpGreater is ">".
	OpGreater
	// OpGreaterEqual is ">=".
	OpGreaterEqual
)

// Comparison compares two sub-expressions. Both sides must have the same
// kind; comparing an INT with a VARCHAR is a runtime error, never a silent
// false.
type Comparison struct {
	Op    CompareOp
	Left  Expression
	Right Expression
}

// Eval implements Expression. The result is always a BOOL value.
func (c Comparison) Eval(tuple types.Tuple) (types.Value, error) {
	left, err := c.Left.Eval(tuple)
	if err != nil {
		return types.Value{}, fmt.Errorf("left side of comparison: %w", err)
	}
	right, err := c.Right.Eval(tuple)
	if err != nil {
		return types.Value{}, fmt.Errorf("right side of comparison: %w", err)
	}
	cmp, err := compareValues(left, right)
	if err != nil {
		return types.Value{}, err
	}
	var result bool
	switch c.Op {
	case OpEqual:
		result = cmp == 0
	case OpNotEqual:
		result = cmp != 0
	case OpLess:
		result = cmp < 0
	case OpLessEqual:
		result = cmp <= 0
	case OpGreater:
		result = cmp > 0
	case OpGreaterEqual:
		result = cmp >= 0
	default:
		return types.Value{}, fmt.Errorf("unknown compare op %d", uint8(c.Op))
	}
	return types.BoolValue(result), nil
}

// compareValues returns -1, 0 or 1. Values of different kinds are an error.
func compareValues(left, right types.Value) (int, error) {
	if left.Kind() != right.Kind() {
		return 0, fmt.Errorf("%w: cannot compare %s with %s", types.ErrTypeMismatch, left.Kind(), right.Kind())
	}
	switch left.Kind() {
	case types.KindInt:
		l, _ := left.AsInt()
		r, _ := right.AsInt()
		switch {
		case l < r:
			return -1, nil
		case l > r:
			return 1, nil
		}
		return 0, nil
	case types.KindVarchar:
		l, _ := left.AsVarchar()
		r, _ := right.AsVarchar()
		switch {
		case l < r:
			return -1, nil
		case l > r:
			return 1, nil
		}
		return 0, nil
	case types.KindBool:
		l, _ := left.AsBool()
		r, _ := right.AsBool()
		if l == r {
			return 0, nil
		}
		if !l {
			return -1, nil
		}
		return 1, nil
	default:
		return 0, fmt.Errorf("%w: kind %s has no ordering", types.ErrTypeMismatch, left.Kind())
	}
}

// And is the logical conjunction of its sub-expressions. Short-circuit: if
// the left side evaluates to false the right side is not evaluated.
type And struct {
	Left  Expression
	Right Expression
}

// Eval implements Expression.
func (a And) Eval(tuple types.Tuple) (types.Value, error) {
	left, err := a.Left.Eval(tuple)
	if err != nil {
		return types.Value{}, err
	}
	lb, err := left.AsBool()
	if err != nil {
		return types.Value{}, fmt.Errorf("And expects BOOL operands, left is %s", left.Kind())
	}
	if !lb {
		return types.BoolValue(false), nil
	}
	right, err := a.Right.Eval(tuple)
	if err != nil {
		return types.Value{}, err
	}
	rb, err := right.AsBool()
	if err != nil {
		return types.Value{}, fmt.Errorf("And expects BOOL operands, right is %s", right.Kind())
	}
	return types.BoolValue(rb), nil
}

// Not negates a BOOL expression.
type Not struct {
	Inner Expression
}

// Eval implements Expression.
func (n Not) Eval(tuple types.Tuple) (types.Value, error) {
	v, err := n.Inner.Eval(tuple)
	if err != nil {
		return types.Value{}, err
	}
	b, err := v.AsBool()
	if err != nil {
		return types.Value{}, fmt.Errorf("Not expects a BOOL operand, got %s", v.Kind())
	}
	return types.BoolValue(!b), nil
}
