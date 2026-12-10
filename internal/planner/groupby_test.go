package planner_test

import (
	"fmt"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/planner"
)

func aggregateOf(t *testing.T, sql string) *plan.Aggregate {
	t.Helper()
	node, err := planner.Select(cat(t), stmt(t, sql))
	assert.NoError(t, err)

	project, ok := node.(*plan.Project)
	assert.True(t, ok)
	agg, ok := project.Input.(*plan.Aggregate)
	assert.True(t, ok)
	return agg
}

func projectionOf(t *testing.T, sql string) []string {
	t.Helper()
	node, err := planner.Select(cat(t), stmt(t, sql))
	assert.NoError(t, err)

	project, ok := node.(*plan.Project)
	assert.True(t, ok)
	out := make([]string, len(project.Columns))
	for i, c := range project.Columns {
		out[i] = fmt.Sprintf("%v", c.Expr)
	}
	return out
}

func slotsOf(t *testing.T, sql string) []int {
	t.Helper()
	node, err := planner.Select(cat(t), stmt(t, sql))
	assert.NoError(t, err)

	var out []int
	for _, c := range node.(*plan.Project).Columns {
		collectSlots(c.Expr, &out)
	}
	return out
}

func collectSlots(expr ast.Expression, out *[]int) {
	switch e := expr.(type) {
	case *ast.Slot:
		*out = append(*out, e.Index)
	case *ast.Binary:
		collectSlots(e.Left, out)
		collectSlots(e.Right, out)
	case *ast.Unary:
		collectSlots(e.Operand, out)
	}
}

// Group keys take the low slot indices and the aggregates follow, which is the
// contract the operator's output row depends on.
func TestGroupKeysComeBeforeAggregateSlots(t *testing.T) {
	agg := aggregateOf(t, "SELECT a, count(*), sum(c) FROM t GROUP BY a")

	assert.Equal(t, 1, len(agg.GroupBy))
	assert.Equal(t, "a", fmt.Sprintf("%v", agg.GroupBy[0]))
	assert.Equal(t, 2, len(agg.Aggs))
	assert.DeepEqual(t, []int{0, 1, 2}, slotsOf(t, "SELECT a, count(*), sum(c) FROM t GROUP BY a"))
}

func TestTwoGroupKeysShiftTheAggregateSlots(t *testing.T) {
	assert.DeepEqual(t, []int{0, 1, 2},
		slotsOf(t, "SELECT a, b, count(*) FROM t GROUP BY a, b"))
}

// A select-list expression that matches a group key becomes that key's slot
// rather than being recursed into, so GROUP BY a + b works.
func TestGroupKeyExpressionMatchesWholeExpression(t *testing.T) {
	agg := aggregateOf(t, "SELECT a + c, count(*) FROM t GROUP BY a + c")

	assert.Equal(t, 1, len(agg.GroupBy))
	assert.DeepEqual(t, []string{"(+ a c)", "count(*)"},
		projectionOf(t, "SELECT a + c, count(*) FROM t GROUP BY a + c"))
	assert.DeepEqual(t, []int{0, 1}, slotsOf(t, "SELECT a + c, count(*) FROM t GROUP BY a + c"))
}

// GROUP BY with no aggregate is still an aggregate query, which is how a
// distinct gets expressed.
func TestGroupByWithoutAnAggregate(t *testing.T) {
	agg := aggregateOf(t, "SELECT a FROM t GROUP BY a")

	assert.Equal(t, 1, len(agg.GroupBy))
	assert.Equal(t, 0, len(agg.Aggs))
	assert.DeepEqual(t, []int{0}, slotsOf(t, "SELECT a FROM t GROUP BY a"))
}

// Neither a key nor inside an aggregate, so there is no single value to report.
func TestUngroupedColumnIsRejected(t *testing.T) {
	_, err := planner.Select(cat(t), stmt(t, "SELECT a, b, count(*) FROM t GROUP BY a"))
	assert.ErrorContains(t, err, "must appear")
	assert.ErrorContains(t, err, "b")
}

// A column inside an aggregate does not have to be grouped: that is the whole
// point of the aggregate.
func TestAggregateArgumentNeedNotBeGrouped(t *testing.T) {
	agg := aggregateOf(t, "SELECT a, sum(b) FROM t GROUP BY a")

	assert.Equal(t, 1, len(agg.Aggs))
	assert.Equal(t, "b", fmt.Sprintf("%v", agg.Aggs[0].Arg))
}

// No aggregate and no GROUP BY leaves the plan exactly as it was before this
// stage: no aggregate node, columns untouched.
func TestPlainSelectHasNoAggregateNode(t *testing.T) {
	node, err := planner.Select(cat(t), stmt(t, "SELECT a FROM t"))
	assert.NoError(t, err)

	project, ok := node.(*plan.Project)
	assert.True(t, ok)
	if _, isAgg := project.Input.(*plan.Aggregate); isAgg {
		t.Fatal("a plain select should not build an aggregate node")
	}
}
