package engine_test

import (
	"strings"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// bob has a NULL dept and so matches nothing; legal has nobody in it. A left
// join keeps bob and still drops legal.
func TestLeftJoinKeepsEveryLeftRow(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng, "SELECT e.name, d.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id ORDER BY e.id")

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("ada"), values.NewText("eng")},
		{values.NewText("alan"), values.NewText("ops")},
		{values.NewText("grace"), values.NewText("eng")},
		{values.NewText("bob"), values.NewNull()},
	}, res.Rows)
}

// The pair that has to differ. In ON, the condition decides what counts as a
// match and unmatched left rows survive padded. In WHERE, it filters the padded
// rows away afterwards, which is an inner join with extra steps.
func TestOnVersusWhereOnALeftJoin(t *testing.T) {
	eng := joinEngine(t)

	on := mustExec(t, eng,
		"SELECT e.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id AND d.name = 'eng' ORDER BY e.id")
	assert.DeepEqual(t, []string{"ada", "alan", "grace", "bob"}, texts(on))

	where := mustExec(t, eng,
		"SELECT e.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id WHERE d.name = 'eng' ORDER BY e.id")
	assert.DeepEqual(t, []string{"ada", "grace"}, texts(where))
}

// Same rule stated the other way: any WHERE predicate on the null-supplying
// side drops the padded rows, so the result collapses to the inner join.
func TestWhereOnTheRightSideCollapsesToAnInnerJoin(t *testing.T) {
	eng := joinEngine(t)

	left := mustExec(t, eng,
		"SELECT e.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id WHERE d.id > 0 ORDER BY e.id")
	inner := mustExec(t, eng,
		"SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id ORDER BY e.id")

	assert.DeepEqual(t, inner.Rows, left.Rows)
	assert.DeepEqual(t, []string{"ada", "alan", "grace"}, texts(left))
}

// A predicate on the preserved side is free to run before the join, and the
// answer must not change when it does.
func TestWhereOnTheLeftSideOfALeftJoin(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng,
		"SELECT e.name, d.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id WHERE e.id > 2 ORDER BY e.id")

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("grace"), values.NewText("eng")},
		{values.NewText("bob"), values.NewNull()},
	}, res.Rows)
}

func TestLeftJoinWithNoMatchesAtAll(t *testing.T) {
	eng := joinEngine(t)
	mustExec(t, eng, "CREATE TABLE empty (id INT, name TEXT)")

	res := mustExec(t, eng, "SELECT e.name FROM emp AS e LEFT JOIN empty AS x ON e.id = x.id ORDER BY e.id")
	assert.DeepEqual(t, []string{"ada", "alan", "grace", "bob"}, texts(res))
}

func TestLeftJoinUnderOrderByAndLimit(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng,
		"SELECT e.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id ORDER BY d.name, e.id LIMIT 2")

	// bob's NULL department sorts first
	assert.DeepEqual(t, []string{"bob", "ada"}, texts(res))
}

// A left join chained onto an inner one: the inner condition is still placed by
// the planner, the outer one rides on the operator.
func TestInnerThenLeftJoin(t *testing.T) {
	eng := joinEngine(t)
	mustExec(t, eng, "CREATE TABLE loc (dept INT, city TEXT)")
	mustExec(t, eng, "INSERT INTO loc VALUES (10, 'berlin')")

	res := mustExec(t, eng, `SELECT e.name, l.city FROM emp AS e
		JOIN dept AS d ON e.dept = d.id
		LEFT JOIN loc AS l ON d.id = l.dept
		ORDER BY e.id`)

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("ada"), values.NewText("berlin")},
		{values.NewText("alan"), values.NewNull()},
		{values.NewText("grace"), values.NewText("berlin")},
	}, res.Rows)
}

func TestExplainShowsTheLeftJoinCondition(t *testing.T) {
	eng := joinEngine(t)

	want := strings.Join([]string{
		"(project e.name)",
		"  (left-join (on (= e.dept d.id)))",
		"    (seqscan emp)",
		"    (seqscan dept)",
	}, "\n")
	assert.Equal(t, want, explain(t, eng, "SELECT e.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id"))
}

// An index on the null-supplying side is never used for the join itself, and
// the answer must not depend on one existing.
func TestLeftJoinAgreesWithAndWithoutAnIndex(t *testing.T) {
	eng := joinEngine(t)

	before := texts(mustExec(t, eng, "SELECT e.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id ORDER BY e.id"))
	mustExec(t, eng, "CREATE INDEX idx_dept_id ON dept (id)")
	after := texts(mustExec(t, eng, "SELECT e.name FROM emp AS e LEFT JOIN dept AS d ON e.dept = d.id ORDER BY e.id"))

	assert.DeepEqual(t, before, after)
	assert.DeepEqual(t, []string{"ada", "alan", "grace", "bob"}, after)
}
