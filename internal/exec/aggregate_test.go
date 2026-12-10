package exec

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/storage"
	"github.com/vatsalpatel/sqlette/internal/token"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// One table per accumulator, because the NULL rules differ per function and
// each one is a separate decision rather than a variation of the others.
func feed(acc accumulator, vs ...values.Value) values.Value {
	for _, v := range vs {
		acc.add(v)
	}
	return acc.result()
}

var (
	i1   = values.NewInteger(1)
	i2   = values.NewInteger(2)
	i5   = values.NewInteger(5)
	r2_5 = values.NewReal(2.5)
	null = values.NewNull()
	txt  = values.NewText("b")
)

// count skips NULLs. count(*) reaches it as a constant 1, so the same
// accumulator serves both forms without a flag.
func TestCountAccumulator(t *testing.T) {
	assert.DeepEqual(t, values.NewInteger(0), feed(&countAcc{}))
	assert.DeepEqual(t, values.NewInteger(3), feed(&countAcc{}, i1, i2, i5))
	assert.DeepEqual(t, values.NewInteger(2), feed(&countAcc{}, i1, null, i5))
	assert.DeepEqual(t, values.NewInteger(0), feed(&countAcc{}, null, null))
	assert.DeepEqual(t, values.NewInteger(3), feed(&countAcc{}, i1, i1, i1))
}

// sum of nothing is NULL, not zero, and it stays INTEGER until one REAL
// arrives.
func TestSumAccumulator(t *testing.T) {
	assert.DeepEqual(t, null, feed(&sumAcc{}))
	assert.DeepEqual(t, null, feed(&sumAcc{}, null, null))
	assert.DeepEqual(t, values.NewInteger(8), feed(&sumAcc{}, i1, i2, i5))
	assert.DeepEqual(t, values.NewInteger(6), feed(&sumAcc{}, i1, null, i5))
	assert.DeepEqual(t, values.NewReal(3.5), feed(&sumAcc{}, i1, r2_5))
	assert.DeepEqual(t, values.NewReal(5.0), feed(&sumAcc{}, r2_5, r2_5))
}

// avg is always REAL and NULL when nothing counted, so an integer input still
// comes back as a float.
func TestAvgAccumulator(t *testing.T) {
	assert.DeepEqual(t, null, feed(&avgAcc{}))
	assert.DeepEqual(t, null, feed(&avgAcc{}, null))
	assert.DeepEqual(t, values.NewReal(2.0), feed(&avgAcc{}, i1, i2, values.NewInteger(3)))
	assert.DeepEqual(t, values.NewReal(5.0), feed(&avgAcc{}, i5))
	assert.DeepEqual(t, values.NewReal(3.0), feed(&avgAcc{}, i1, null, i5))
	assert.DeepEqual(t, values.NewReal(1.75), feed(&avgAcc{}, i1, r2_5))
}

func TestMinAndMaxAccumulators(t *testing.T) {
	min := func(vs ...values.Value) values.Value { return feed(&extremeAcc{want: -1}, vs...) }
	max := func(vs ...values.Value) values.Value { return feed(&extremeAcc{want: 1}, vs...) }

	assert.DeepEqual(t, null, min())
	assert.DeepEqual(t, null, max())
	assert.DeepEqual(t, null, min(null, null))

	assert.DeepEqual(t, i1, min(i2, i1, i5))
	assert.DeepEqual(t, i5, max(i2, i1, i5))

	// NULLs are ignored rather than being the smallest value
	assert.DeepEqual(t, i1, min(null, i1, null))
	assert.DeepEqual(t, i1, max(null, i1, null))

	// ordering across storage classes follows values.Compare
	assert.DeepEqual(t, i1, min(txt, i1))
	assert.DeepEqual(t, txt, max(txt, i1))
}

func TestNewAccumulatorPicksTheRightKind(t *testing.T) {
	cases := []struct {
		name string
		want values.Value
	}{
		{"count", values.NewInteger(2)},
		{"sum", values.NewInteger(6)},
		{"avg", values.NewReal(3.0)},
		{"min", i1},
		{"max", i5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.DeepEqual(t, c.want, feed(newAccumulator(c.name), i1, i5))
		})
	}
}

// The operator itself. Build the plan node by hand, since the planner only
// emits one when the select list actually aggregates.
func aggNode(input plan.Node, calls ...plan.AggCall) *plan.Aggregate {
	return &plan.Aggregate{Input: input, Aggs: calls}
}

func starCall(label string) plan.AggCall {
	return plan.AggCall{Name: "count", Star: true, Label: label}
}

func argCall(name, label string, arg ast.Expression) plan.AggCall {
	return plan.AggCall{Name: name, Arg: arg, Label: label}
}

var aggRows = []storage.Row{
	{values.NewInteger(1), values.NewText("a")},
	{values.NewInteger(5), values.NewText("b")},
	{values.NewNull(), values.NewText("c")},
}

func TestAggregateOverTheWholeInput(t *testing.T) {
	s := newIndexedStore(t, []int{0}, aggRows)

	node := aggNode(seqScanNode(),
		starCall("count(*)"),
		argCall("count", "count(a)", col("a")),
		argCall("sum", "sum(a)", col("a")),
		argCall("min", "min(a)", col("a")),
		argCall("max", "max(a)", col("a")),
	)

	rows := runPlan(t, node, s)
	assert.Equal(t, 1, len(rows))
	assert.DeepEqual(t, storage.Row{
		values.NewInteger(3),
		values.NewInteger(2),
		values.NewInteger(6),
		values.NewInteger(1),
		values.NewInteger(5),
	}, rows[0])
}

// The rule that catches everyone: no GROUP BY means one group, so an empty
// input still produces exactly one row.
func TestAggregateOnEmptyInputReturnsOneRow(t *testing.T) {
	s := newIndexedStore(t, []int{0}, nil)

	node := aggNode(seqScanNode(),
		starCall("count(*)"),
		argCall("sum", "sum(a)", col("a")),
		argCall("avg", "avg(a)", col("a")),
		argCall("min", "min(a)", col("a")),
	)

	rows := runPlan(t, node, s)
	assert.Equal(t, 1, len(rows))
	assert.DeepEqual(t, storage.Row{
		values.NewInteger(0),
		values.NewNull(),
		values.NewNull(),
		values.NewNull(),
	}, rows[0])
}

// The output scope is named by each call's label, which is what makes the
// column header read count(*) after the call became a slot.
func TestAggregateScopeIsLabelled(t *testing.T) {
	s := newIndexedStore(t, []int{0}, aggRows)

	_, scope, err := Build(aggNode(seqScanNode(), starCall("count(*)"), argCall("sum", "sum(a)", col("a"))), s)
	assert.NoError(t, err)
	assert.DeepEqual(t, Scope{{Name: "count(*)"}, {Name: "sum(a)"}}, scope)
}

// WHERE sits below the aggregate, so it decides which rows are counted.
func TestAggregateCountsOnlyFilteredRows(t *testing.T) {
	s := newIndexedStore(t, []int{0}, aggRows)

	node := aggNode(&plan.Filter{
		Input:     seqScanNode(),
		Predicate: bin(token.GT, col("a"), intLit("1")),
	}, starCall("count(*)"))

	assert.DeepEqual(t, storage.Row{values.NewInteger(1)}, runPlan(t, node, s)[0])
}

// Aggregating over an expression rather than a bare column.
func TestAggregateOverAnExpression(t *testing.T) {
	s := newIndexedStore(t, []int{0}, aggRows)

	node := aggNode(seqScanNode(), argCall("sum", "sum((* a 2))", bin(token.STAR, col("a"), intLit("2"))))
	assert.DeepEqual(t, storage.Row{values.NewInteger(12)}, runPlan(t, node, s)[0])
}

func TestAggregateRescans(t *testing.T) {
	s := newIndexedStore(t, []int{0}, aggRows)

	op, _, err := Build(aggNode(seqScanNode(), starCall("count(*)")), s)
	assert.NoError(t, err)

	for range 3 {
		rows := drain(t, op)
		assert.Equal(t, 1, len(rows))
		assert.DeepEqual(t, storage.Row{values.NewInteger(3)}, rows[0])
	}
}

func TestAggregateArgumentIsValidatedAtPlanTime(t *testing.T) {
	s := newIndexedStore(t, []int{0}, nil)

	_, _, err := Build(aggNode(seqScanNode(), argCall("sum", "sum(nosuch)", col("nosuch"))), s)
	assert.ErrorContains(t, err, "nosuch")
}

// A slot is an ordinary operand once the aggregate has filled it, so the
// projection can do arithmetic on one.
func TestSlotsEvaluateAgainstTheAggregateRow(t *testing.T) {
	s := newIndexedStore(t, []int{0}, aggRows)

	node := &plan.Project{
		Input: aggNode(seqScanNode(), starCall("count(*)"), argCall("sum", "sum(a)", col("a"))),
		Columns: []ast.ResultColumn{
			resultCol(bin(token.PLUS, &ast.Slot{Index: 0, Label: "count(*)"}, intLit("1")), ""),
			resultCol(&ast.Slot{Index: 1, Label: "sum(a)"}, "total"),
		},
	}

	rows := runPlan(t, node, s)
	assert.DeepEqual(t, storage.Row{values.NewInteger(4), values.NewInteger(6)}, rows[0])
}

func TestSlotOutOfRangeIsAnError(t *testing.T) {
	s := newIndexedStore(t, []int{0}, aggRows)

	node := &plan.Project{
		Input:   aggNode(seqScanNode(), starCall("count(*)")),
		Columns: []ast.ResultColumn{resultCol(&ast.Slot{Index: 7, Label: "count(*)"}, "")},
	}
	op, _, err := Build(node, s)
	assert.NoError(t, err)
	assert.NoError(t, op.Open())
	_, err = op.Next()
	assert.ErrorContains(t, err, "slot")
}
