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

func groupNode(input plan.Node, keys []ast.Expression, calls ...plan.AggCall) *plan.Aggregate {
	return &plan.Aggregate{Input: input, GroupBy: keys, Aggs: calls}
}

// a is the group key, name is the payload: two rows in group 1, one in group 5,
// one with a NULL key.
var groupRows = []storage.Row{
	{values.NewInteger(1), values.NewText("a")},
	{values.NewInteger(5), values.NewText("b")},
	{values.NewInteger(1), values.NewText("c")},
	{values.NewNull(), values.NewText("d")},
}

func TestGroupByOneKey(t *testing.T) {
	s := newIndexedStore(t, []int{0}, groupRows)

	node := groupNode(seqScanNode(), []ast.Expression{col("a")}, starCall("count(*)"))

	assert.DeepEqual(t, []storage.Row{
		{values.NewInteger(1), values.NewInteger(2)},
		{values.NewInteger(5), values.NewInteger(1)},
		{values.NewNull(), values.NewInteger(1)},
	}, runPlan(t, node, s))
}

// Groups come out in the order they were first seen, which is deterministic
// without being sorted.
func TestGroupOrderIsFirstSeen(t *testing.T) {
	s := newIndexedStore(t, []int{0}, []storage.Row{
		{values.NewInteger(9), values.NewText("a")},
		{values.NewInteger(2), values.NewText("b")},
		{values.NewInteger(9), values.NewText("c")},
		{values.NewInteger(5), values.NewText("d")},
	})

	node := groupNode(seqScanNode(), []ast.Expression{col("a")}, starCall("count(*)"))
	rows := runPlan(t, node, s)

	keys := []values.Value{rows[0][0], rows[1][0], rows[2][0]}
	assert.DeepEqual(t, []values.Value{
		values.NewInteger(9), values.NewInteger(2), values.NewInteger(5),
	}, keys)
}

// NULL is a group rather than a skipped row, unlike its treatment inside the
// accumulators.
func TestNullIsItsOwnGroup(t *testing.T) {
	s := newIndexedStore(t, []int{0}, []storage.Row{
		{values.NewNull(), values.NewText("a")},
		{values.NewNull(), values.NewText("b")},
	})

	node := groupNode(seqScanNode(), []ast.Expression{col("a")}, starCall("count(*)"))

	assert.DeepEqual(t, []storage.Row{
		{values.NewNull(), values.NewInteger(2)},
	}, runPlan(t, node, s))
}

// 1 and 1.0 compare equal, so they share a group, and the group reports the
// value from the row that created it.
func TestIntegerAndIntegralRealShareAGroup(t *testing.T) {
	s := newIndexedStore(t, []int{0}, []storage.Row{
		{values.NewReal(1.0), values.NewText("first")},
		{values.NewInteger(1), values.NewText("second")},
		{values.NewReal(1.5), values.NewText("third")},
	})

	node := groupNode(seqScanNode(), []ast.Expression{col("a")}, starCall("count(*)"))
	rows := runPlan(t, node, s)

	assert.Equal(t, 2, len(rows))
	assert.DeepEqual(t, storage.Row{values.NewReal(1.0), values.NewInteger(2)}, rows[0])
	assert.DeepEqual(t, storage.Row{values.NewReal(1.5), values.NewInteger(1)}, rows[1])
}

// Text and blob keys go through the same record encoding as everything else.
func TestGroupByTextKeys(t *testing.T) {
	s := newIndexedStore(t, []int{0}, []storage.Row{
		{values.NewInteger(1), values.NewText("x")},
		{values.NewInteger(2), values.NewText("y")},
		{values.NewInteger(3), values.NewText("x")},
	})

	node := groupNode(seqScanNode(), []ast.Expression{col("name")}, argCall("sum", "sum(a)", col("a")))

	assert.DeepEqual(t, []storage.Row{
		{values.NewText("x"), values.NewInteger(4)},
		{values.NewText("y"), values.NewInteger(2)},
	}, runPlan(t, node, s))
}

func TestGroupByTwoKeys(t *testing.T) {
	s := newIndexedStore(t, []int{0}, []storage.Row{
		{values.NewInteger(1), values.NewText("x")},
		{values.NewInteger(1), values.NewText("y")},
		{values.NewInteger(1), values.NewText("x")},
		{values.NewInteger(2), values.NewText("x")},
	})

	node := groupNode(seqScanNode(),
		[]ast.Expression{col("a"), col("name")},
		starCall("count(*)"))

	assert.DeepEqual(t, []storage.Row{
		{values.NewInteger(1), values.NewText("x"), values.NewInteger(2)},
		{values.NewInteger(1), values.NewText("y"), values.NewInteger(1)},
		{values.NewInteger(2), values.NewText("x"), values.NewInteger(1)},
	}, runPlan(t, node, s))
}

// The two right answers for empty input: with a key, no rows; without one, a
// single row carrying the empty aggregates.
func TestEmptyInputWithAndWithoutAKey(t *testing.T) {
	s := newIndexedStore(t, []int{0}, nil)

	grouped := groupNode(seqScanNode(), []ast.Expression{col("a")}, starCall("count(*)"))
	assert.Equal(t, 0, len(runPlan(t, grouped, s)))

	ungrouped := groupNode(seqScanNode(), nil, starCall("count(*)"))
	assert.DeepEqual(t, []storage.Row{{values.NewInteger(0)}}, runPlan(t, ungrouped, s))
}

// The scope is keys then aggregates, which is what the slot indices assume.
func TestGroupedScopeIsKeysThenAggregates(t *testing.T) {
	s := newIndexedStore(t, []int{0}, groupRows)

	_, scope, err := Build(groupNode(seqScanNode(),
		[]ast.Expression{col("a")},
		starCall("count(*)"), argCall("sum", "sum(a)", col("a"))), s)
	assert.NoError(t, err)

	assert.DeepEqual(t, Scope{
		{Name: "a"},
		{Name: "count(*)"},
		{Name: "sum(a)"},
	}, scope)
}

func TestGroupByAnExpression(t *testing.T) {
	s := newIndexedStore(t, []int{0}, []storage.Row{
		{values.NewInteger(1), values.NewText("a")},
		{values.NewInteger(2), values.NewText("b")},
		{values.NewInteger(3), values.NewText("c")},
		{values.NewInteger(4), values.NewText("d")},
	})

	node := groupNode(seqScanNode(),
		[]ast.Expression{bin(token.PERCENT, col("a"), intLit("2"))},
		starCall("count(*)"))

	assert.DeepEqual(t, []storage.Row{
		{values.NewInteger(1), values.NewInteger(2)},
		{values.NewInteger(0), values.NewInteger(2)},
	}, runPlan(t, node, s))
}

func TestGroupedAggregateRescans(t *testing.T) {
	s := newIndexedStore(t, []int{0}, groupRows)

	op, _, err := Build(groupNode(seqScanNode(), []ast.Expression{col("a")}, starCall("count(*)")), s)
	assert.NoError(t, err)

	for range 3 {
		assert.Equal(t, 3, len(drain(t, op)))
	}
}

func TestGroupKeyIsValidatedAtPlanTime(t *testing.T) {
	s := newIndexedStore(t, []int{0}, nil)

	_, _, err := Build(groupNode(seqScanNode(), []ast.Expression{col("nosuch")}, starCall("count(*)")), s)
	assert.ErrorContains(t, err, "nosuch")
}
