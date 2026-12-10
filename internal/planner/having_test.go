package planner_test

import (
	"fmt"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/planner"
)

// HAVING is a filter above the aggregate, the sort above that, and the
// projection above both. The order is the semantics.
func TestHavingPipelineOrder(t *testing.T) {
	node, err := planner.Select(cat(t), stmt(t,
		"SELECT a, count(*) FROM t WHERE c > 0 GROUP BY a HAVING count(*) > 1 ORDER BY count(*) DESC LIMIT 3"))
	assert.NoError(t, err)

	limit, ok := node.(*plan.Limit)
	assert.True(t, ok)
	project, ok := limit.Input.(*plan.Project)
	assert.True(t, ok)
	sort, ok := project.Input.(*plan.Sort)
	assert.True(t, ok)
	having, ok := sort.Input.(*plan.Filter)
	assert.True(t, ok)
	agg, ok := having.Input.(*plan.Aggregate)
	assert.True(t, ok)
	where, ok := agg.Input.(*plan.Filter)
	assert.True(t, ok)
	mustSeqScan(t, where.Input)

	assert.Equal(t, "(> count(*) 1)", fmt.Sprintf("%v", having.Predicate))
	assert.Equal(t, "(> c 0)", fmt.Sprintf("%v", where.Predicate))
}

// The HAVING predicate is rewritten through the same extractor as the select
// list, so the aggregate it names becomes a slot.
func TestHavingReferencesSlots(t *testing.T) {
	node, err := planner.Select(cat(t), stmt(t,
		"SELECT a, count(*) FROM t GROUP BY a HAVING count(*) > 1"))
	assert.NoError(t, err)

	having := node.(*plan.Project).Input.(*plan.Filter)
	var slots []int
	collectSlots(having.Predicate, &slots)
	assert.DeepEqual(t, []int{1}, slots)
}

// An aggregate that appears only in HAVING still gets its own slot, which is
// why grouped is decided after every clause has been rewritten.
func TestAggregateOnlyInHavingGetsASlot(t *testing.T) {
	agg := aggregateOf2(t, "SELECT a FROM t GROUP BY a HAVING sum(c) > 10")

	assert.Equal(t, 1, len(agg.Aggs))
	assert.Equal(t, "sum(c)", agg.Aggs[0].Label)
}

func aggregateOf2(t *testing.T, sql string) *plan.Aggregate {
	t.Helper()
	node, err := planner.Select(cat(t), stmt(t, sql))
	assert.NoError(t, err)

	input := node.(*plan.Project).Input
	if f, ok := input.(*plan.Filter); ok {
		input = f.Input
	}
	if s, ok := input.(*plan.Sort); ok {
		input = s.Input
		if f, ok := input.(*plan.Filter); ok {
			input = f.Input
		}
	}
	agg, ok := input.(*plan.Aggregate)
	assert.True(t, ok)
	return agg
}

// An aggregate found only in ORDER BY turns the query into an aggregate query
// too, and gets a slot after the ones the select list claimed.
func TestAggregateOnlyInOrderByGetsASlot(t *testing.T) {
	agg := aggregateOf2(t, "SELECT a, count(*) FROM t GROUP BY a ORDER BY sum(c)")

	assert.Equal(t, 2, len(agg.Aggs))
	assert.Equal(t, "count(*)", agg.Aggs[0].Label)
	assert.Equal(t, "sum(c)", agg.Aggs[1].Label)
}

// HAVING with no GROUP BY makes the whole input one group.
func TestHavingWithoutGroupBy(t *testing.T) {
	agg := aggregateOf2(t, "SELECT count(*) FROM t HAVING count(*) > 1")

	assert.Equal(t, 0, len(agg.GroupBy))
	assert.Equal(t, 1, len(agg.Aggs))
}

// HAVING alone, with no aggregate anywhere, still aggregates: the clause only
// makes sense against a group.
func TestHavingAloneForcesAggregation(t *testing.T) {
	_, err := planner.Select(cat(t), stmt(t, "SELECT a FROM t HAVING a > 1"))
	assert.ErrorContains(t, err, "must appear")
}

func TestSortKeysResolveThroughSlots(t *testing.T) {
	cases := []struct {
		sql  string
		want string
	}{
		{"SELECT a, count(*) FROM t GROUP BY a ORDER BY count(*) DESC", "count(*)"},
		{"SELECT a, count(*) FROM t GROUP BY a ORDER BY 2", "count(*)"},
		{"SELECT a, count(*) AS n FROM t GROUP BY a ORDER BY n", "count(*)"},
		{"SELECT a, count(*) FROM t GROUP BY a ORDER BY a", "a"},
		{"SELECT a, count(*) FROM t GROUP BY a ORDER BY 1", "a"},
	}
	for _, c := range cases {
		t.Run(c.sql, func(t *testing.T) {
			node, err := planner.Select(cat(t), stmt(t, c.sql))
			assert.NoError(t, err)

			sort, ok := node.(*plan.Project).Input.(*plan.Sort)
			assert.True(t, ok)
			assert.Equal(t, c.want, fmt.Sprintf("%v", sort.Keys[0].Expr))
		})
	}
}

// The bare-column rule now covers HAVING and the sort keys, not only the
// select list.
func TestBareColumnsRejectedEverywhere(t *testing.T) {
	cases := []string{
		"SELECT a, count(*) FROM t GROUP BY a HAVING b > 1",
		"SELECT a, count(*) FROM t GROUP BY a ORDER BY b",
		"SELECT count(*) FROM t ORDER BY a",
	}
	for _, sql := range cases {
		t.Run(sql, func(t *testing.T) {
			_, err := planner.Select(cat(t), stmt(t, sql))
			assert.ErrorContains(t, err, "must appear")
		})
	}
}

// A column inside an aggregate is fine in HAVING, same as in the select list.
func TestHavingAggregateArgumentNeedNotBeGrouped(t *testing.T) {
	_, err := planner.Select(cat(t), stmt(t, "SELECT a FROM t GROUP BY a HAVING sum(b) > 1"))
	assert.NoError(t, err)
}

// No aggregate, no GROUP BY, no HAVING: the plan is exactly what Stage D built.
func TestPlainSelectKeepsItsSortKeys(t *testing.T) {
	node, err := planner.Select(cat(t), stmt(t, "SELECT a FROM t ORDER BY b DESC"))
	assert.NoError(t, err)

	sort, ok := node.(*plan.Project).Input.(*plan.Sort)
	assert.True(t, ok)
	assert.Equal(t, "b", fmt.Sprintf("%v", sort.Keys[0].Expr))
	assert.True(t, sort.Keys[0].Desc)
}
