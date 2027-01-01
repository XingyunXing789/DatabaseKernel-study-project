// Package optimizer rewrites an executor pipeline into an equivalent one
// that is expected to do less work. It is a small rule-based optimizer:
// each rule sees one operator (plus, for index selection, the table behind
// its scan), checks whether the rule applies, and rebuilds the node when it
// does. Every rewrite preserves the output rows; tests compare optimized and
// unoptimized plans on the same data.
//
// Rules implemented today:
//
//   - predicate pushdown: Filter(Project(child)) becomes Project(Filter(child)),
//     so the predicate runs before the projection materializes new tuples
//     and can be pushed further down to the scan.
//   - index selection: Filter(SeqScan(table)) becomes Filter(IndexScan(table))
//     when the predicate bounds an indexed INT column. The Filter stays on
//     top as a residual check, so the index range only has to be a superset
//     of the matching rows.
//
// Not implemented on purpose (each needs either statistics or new operators):
// cost-based choice between SeqScan and IndexScan, pushing a filter through
// Limit (changes which rows the limit sees, so it is wrong), OR predicates,
// column pruning, join ordering.
package optimizer

import (
	"fmt"
	"math"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/executor"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// Rule names reported in Step.Rule.
const (
	RulePushdown       = "predicate-pushdown"
	RuleIndexSelection = "index-selection"
)

// Step is one rewrite the optimizer applied, in the order it happened.
type Step struct {
	Rule   string
	Detail string
}

// Result is the rewritten plan together with the steps that produced it.
type Result struct {
	Plan  executor.Executor
	Steps []Step
}

// Optimize returns the rewritten plan. The input plan is not mutated; the
// rewrite builds new operator nodes along the changed paths.
func Optimize(root executor.Executor) executor.Executor {
	return OptimizeWithSteps(root).Plan
}

// OptimizeWithSteps is Optimize plus a trace of the rules that fired. Tests
// and demos use the trace to show why a plan changed.
func OptimizeWithSteps(root executor.Executor) Result {
	if root == nil {
		return Result{}
	}
	plan, steps := optimizeNode(root)
	return Result{Plan: plan, Steps: steps}
}

// optimizeNode rewrites children first (bottom-up), then the node itself.
func optimizeNode(e executor.Executor) (executor.Executor, []Step) {
	switch n := e.(type) {
	case *executor.FilterExec:
		return optimizeFilter(n)
	case *executor.ProjectExec:
		child, steps := optimizeNode(n.Child())
		if child == n.Child() {
			return n, steps
		}
		proj, err := executor.NewProject(child, n.Columns()...)
		if err != nil {
			// Cannot happen for a projection built over this child, but
			// leaving the original node is safer than returning a broken plan.
			return n, steps
		}
		return proj, steps
	case *executor.LimitExec:
		child, steps := optimizeNode(n.Child())
		if child == n.Child() {
			return n, steps
		}
		return executor.NewLimit(child, n.Limit()), steps
	case *executor.InsertExec:
		child, steps := optimizeNode(n.Child())
		if child == n.Child() {
			return n, steps
		}
		return executor.NewInsert(child, n.Target()), steps
	case *executor.DeleteExec:
		child, steps := optimizeNode(n.Child())
		if child == n.Child() {
			return n, steps
		}
		return executor.NewDelete(child, n.Target()), steps
	case *executor.UpdateExec:
		child, steps := optimizeNode(n.Child())
		if child == n.Child() {
			return n, steps
		}
		return executor.NewUpdate(child, n.Target(), n.Setter()), steps
	default:
		// Values, SeqScan, IndexScan and any foreign operator have no
		// children this optimizer knows how to rewrite; leave them as-is.
		return e, nil
	}
}

func optimizeFilter(n *executor.FilterExec) (executor.Executor, []Step) {
	child, steps := optimizeNode(n.Child())

	// Rule 1: Filter(Project(child, cols), pred) -> Project(Filter(child, pred'), cols)
	// only when every column reference in pred can be translated through the
	// projection mapping. An expression type this rule does not understand
	// blocks the rewrite instead of guessing.
	if proj, ok := child.(*executor.ProjectExec); ok {
		if rewritten, ok := remapExpression(n.Predicate(), proj.Indexes()); ok {
			inner, innerSteps := optimizeNode(executor.NewFilter(proj.Child(), rewritten))
			if rebuilt, err := executor.NewProject(inner, proj.Columns()...); err == nil {
				steps = append(steps, Step{
					Rule:   RulePushdown,
					Detail: "moved filter below projection",
				})
				steps = append(steps, innerSteps...)
				return rebuilt, steps
			}
		}
	}

	// Rule 2: Filter(SeqScan(table)) -> Filter(IndexScan(table, range)).
	// The Filter remains above the scan as a residual check.
	if seq, ok := child.(*executor.SeqScanExec); ok {
		if src, ok := seq.Source().(executor.IndexSource); ok {
			if choice, ok := chooseIndex(src, n.Predicate()); ok {
				scan := executor.NewIndexScan(src, choice.indexName, choice.lo, choice.hi)
				detail := fmt.Sprintf("index %s on column %s, key range [%s, %s]",
					choice.indexName, choice.column,
					formatBound(choice.lo, false), formatBound(choice.hi, true))
				if choice.empty {
					detail = fmt.Sprintf("index %s on column %s, contradictory bounds -> empty range", choice.indexName, choice.column)
				}
				steps = append(steps, Step{Rule: RuleIndexSelection, Detail: detail})
				return executor.NewFilter(scan, n.Predicate()), steps
			}
		}
	}

	if child == n.Child() {
		return n, steps
	}
	return executor.NewFilter(child, n.Predicate()), steps
}

// remapExpression rewrites column indexes of pred from the projection's
// output numbering to its child's numbering. It returns false when pred
// contains an expression type this rule does not know how to translate.
func remapExpression(pred executor.Expression, mapIdx []int) (executor.Expression, bool) {
	switch e := pred.(type) {
	case executor.ColumnRef:
		if e.Index < 0 || e.Index >= len(mapIdx) {
			return nil, false
		}
		return executor.ColumnRef{Index: mapIdx[e.Index]}, true
	case executor.Constant:
		return e, true
	case executor.Comparison:
		left, ok := remapExpression(e.Left, mapIdx)
		if !ok {
			return nil, false
		}
		right, ok := remapExpression(e.Right, mapIdx)
		if !ok {
			return nil, false
		}
		return executor.Comparison{Op: e.Op, Left: left, Right: right}, true
	case executor.And:
		left, ok := remapExpression(e.Left, mapIdx)
		if !ok {
			return nil, false
		}
		right, ok := remapExpression(e.Right, mapIdx)
		if !ok {
			return nil, false
		}
		return executor.And{Left: left, Right: right}, true
	case executor.Not:
		inner, ok := remapExpression(e.Inner, mapIdx)
		if !ok {
			return nil, false
		}
		return executor.Not{Inner: inner}, true
	default:
		return nil, false
	}
}

// indexChoice is the index range selected for a predicate.
type indexChoice struct {
	indexName string
	column    string
	lo, hi    int64
	empty     bool
}

// bounds is the key range derived for one indexed column. lo and hi are
// inclusive; the initial range covers every possible int64 key.
type bounds struct {
	lo, hi  int64
	bounded bool
	empty   bool
}

// chooseIndex scans the top-level conjuncts of pred for comparisons between
// an indexed INT column and an integer constant, intersects the bounds per
// column, and picks the first indexed column that received a bound.
//
// Without table statistics any bounded range is assumed to be worth an index
// scan; an unbounded predicate (no constraint, only !=, or non-INT constants)
// leaves the SeqScan in place.
func chooseIndex(src executor.IndexSource, pred executor.Expression) (indexChoice, bool) {
	schema := src.Schema()
	if schema == nil {
		return indexChoice{}, false
	}

	byColumn := make(map[string]*bounds)
	var order []string
	for _, conjunct := range collectConjuncts(pred) {
		column, op, value, ok := matchColumnIntComparison(conjunct, schema)
		if !ok {
			continue
		}
		if _, indexed := src.IndexOn(column); !indexed {
			continue
		}
		b := byColumn[column]
		if b == nil {
			b = &bounds{lo: math.MinInt64, hi: math.MaxInt64}
			byColumn[column] = b
			order = append(order, column)
		}
		applyConstraint(b, op, value)
	}
	if len(order) == 0 {
		return indexChoice{}, false
	}
	column := order[0]
	b := byColumn[column]
	if !b.bounded {
		return indexChoice{}, false
	}
	indexName, ok := src.IndexOn(column)
	if !ok {
		return indexChoice{}, false
	}
	if b.empty || b.lo > b.hi {
		// lo > hi makes IndexScan return no rows without touching the heap.
		return indexChoice{indexName: indexName, column: column, lo: 1, hi: 0, empty: true}, true
	}
	return indexChoice{indexName: indexName, column: column, lo: b.lo, hi: b.hi}, true
}

// collectConjuncts flattens nested And nodes into their individual
// conditions. Every conjunct must be true for a row to pass, so each one is
// a safe source of an index bound.
func collectConjuncts(e executor.Expression) []executor.Expression {
	if a, ok := e.(executor.And); ok {
		out := collectConjuncts(a.Left)
		return append(out, collectConjuncts(a.Right)...)
	}
	return []executor.Expression{e}
}

// matchColumnIntComparison recognizes `column <op> intConstant` or
// `intConstant <op> column` and normalizes the second form by flipping the
// operator so the column is always on the left.
func matchColumnIntComparison(e executor.Expression, schema *types.Schema) (column string, op executor.CompareOp, value int64, ok bool) {
	cmp, isComparison := e.(executor.Comparison)
	if !isComparison {
		return "", 0, 0, false
	}
	switch left := cmp.Left.(type) {
	case executor.ColumnRef:
		right, isConst := cmp.Right.(executor.Constant)
		if !isConst || right.Value.Kind() != types.KindInt {
			return "", 0, 0, false
		}
		if left.Index < 0 || left.Index >= schema.ColumnCount() {
			return "", 0, 0, false
		}
		n, err := right.Value.AsInt()
		if err != nil {
			return "", 0, 0, false
		}
		return schema.ColumnAt(left.Index).Name, cmp.Op, n, true
	case executor.Constant:
		right, isRef := cmp.Right.(executor.ColumnRef)
		if !isRef || left.Value.Kind() != types.KindInt {
			return "", 0, 0, false
		}
		if right.Index < 0 || right.Index >= schema.ColumnCount() {
			return "", 0, 0, false
		}
		n, err := left.Value.AsInt()
		if err != nil {
			return "", 0, 0, false
		}
		return schema.ColumnAt(right.Index).Name, flipOp(cmp.Op), n, true
	default:
		return "", 0, 0, false
	}
}

// flipOp turns `const <op> column` into the equivalent `column <op'> const`.
func flipOp(op executor.CompareOp) executor.CompareOp {
	switch op {
	case executor.OpLess:
		return executor.OpGreater
	case executor.OpLessEqual:
		return executor.OpGreaterEqual
	case executor.OpGreater:
		return executor.OpLess
	case executor.OpGreaterEqual:
		return executor.OpLessEqual
	default:
		return op
	}
}

// applyConstraint intersects b with one comparison on the column. Open
// bounds are converted to inclusive int64 bounds by stepping one away from
// the constant; stepping past the ends of int64 marks the range empty.
func applyConstraint(b *bounds, op executor.CompareOp, v int64) {
	switch op {
	case executor.OpEqual:
		b.bounded = true
		if v > b.lo {
			b.lo = v
		}
		if v < b.hi {
			b.hi = v
		}
	case executor.OpLess:
		b.bounded = true
		if v == math.MinInt64 {
			b.empty = true
			return
		}
		if v-1 < b.hi {
			b.hi = v - 1
		}
	case executor.OpLessEqual:
		b.bounded = true
		if v < b.hi {
			b.hi = v
		}
	case executor.OpGreater:
		b.bounded = true
		if v == math.MaxInt64 {
			b.empty = true
			return
		}
		if v+1 > b.lo {
			b.lo = v + 1
		}
	case executor.OpGreaterEqual:
		b.bounded = true
		if v > b.lo {
			b.lo = v
		}
	default:
		// "!=" cannot be written as one contiguous key range, so it does
		// not bound the index; the residual Filter still checks it.
	}
}

// formatBound prints key bounds with -inf/+inf for the open ends of int64.
func formatBound(v int64, upper bool) string {
	if v == math.MinInt64 && !upper {
		return "-inf"
	}
	if v == math.MaxInt64 && upper {
		return "+inf"
	}
	return fmt.Sprintf("%d", v)
}
