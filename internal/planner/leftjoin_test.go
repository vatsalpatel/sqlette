package planner_test

import (
	"strings"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/planner"
)

// An outer join's condition belongs to the operator, so it stays on the node
// instead of joining the predicate pool the way an inner ON does.
func TestLeftJoinKeepsItsConditionOnTheNode(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(left-join (on (= t.a u.a)))",
		"  (seqscan t)",
		"  (seqscan u)",
	}, "\n"), joinPlan(t, "SELECT * FROM t LEFT JOIN u ON t.a = u.a"))
}

// The null-supplying side takes nothing from the pool. Pushing d.name = 'x'
// into the right scan would keep the unmatched left rows with NULLs instead of
// dropping them, which is a different query.
func TestLeftJoinDoesNotPushIntoTheRightSide(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(filter (= u.d 'x'))",
		"  (left-join (on (= t.a u.a)))",
		"    (seqscan t)",
		"    (seqscan u)",
	}, "\n"), joinPlan(t, "SELECT * FROM t LEFT JOIN u ON t.a = u.a WHERE u.d = 'x'"))
}

// The preserved side is safe: filtering it before the join cannot resurrect or
// destroy a padded row.
func TestLeftJoinStillPushesIntoThePreservedSide(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(left-join (on (= t.a u.a)))",
		"  (filter (= t.b 'x'))",
		"    (seqscan t)",
		"  (seqscan u)",
	}, "\n"), joinPlan(t, "SELECT * FROM t LEFT JOIN u ON t.a = u.a WHERE t.b = 'x'"))
}

// An inner join nested under a left one still pools its own condition, so the
// skip in collectOn has to be per node rather than for the whole subtree.
func TestInnerJoinUnderALeftJoinStillPoolsItsCondition(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(left-join (on (= u.a t2.a)))",
		"  (filter (= t.a u.a))",
		"    (inner-join)",
		"      (seqscan t)",
		"      (seqscan u)",
		"  (seqscan t)",
	}, "\n"), joinPlan(t, "SELECT * FROM t JOIN u ON t.a = u.a LEFT JOIN t AS t2 ON u.a = t2.a"))
}

// An inner condition is enforced by the filter the planner placed, so leaving it
// on the node as well would have the operator evaluate it a second time.
func TestInnerJoinCarriesNoConditionOnTheNode(t *testing.T) {
	filter, ok := joinPlan(t, "SELECT * FROM t JOIN u ON t.a = u.a").(*plan.Filter)
	assert.True(t, ok)
	join, ok := filter.Input.(*plan.Join)
	assert.True(t, ok)
	if join.On != nil {
		t.Fatalf("inner join node carries %v, want the condition only in the filter above", join.On)
	}
}

func TestLeftJoinUnderTheRestOfThePipeline(t *testing.T) {
	node, err := planner.Select(joinCat(t), stmt(t, "SELECT t.b FROM t LEFT JOIN u ON t.a = u.a ORDER BY u.d LIMIT 2"))
	assert.NoError(t, err)

	limit, ok := node.(*plan.Limit)
	assert.True(t, ok)
	sort, ok := limit.Input.(*plan.Project).Input.(*plan.Sort)
	assert.True(t, ok)
	join, ok := sort.Input.(*plan.Join)
	assert.True(t, ok)
	if join.On == nil {
		t.Fatal("left join lost its condition under the pipeline")
	}
}
