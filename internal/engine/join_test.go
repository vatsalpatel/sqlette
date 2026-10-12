package engine_test

import (
	"strings"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/engine"
	"github.com/vatsalpatel/sqlette/internal/lexer"
	"github.com/vatsalpatel/sqlette/internal/parser"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// emp: (1,ada,10) (2,alan,20) (3,grace,10) (4,bob,NULL)
// dept: (10,eng) (20,ops) (30,legal)
func joinEngine(t *testing.T) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(dbPath(t))
	assert.NoError(t, err)
	mustExec(t, eng, "CREATE TABLE emp (id INT, name TEXT, dept INT)")
	mustExec(t, eng, "CREATE TABLE dept (id INT, name TEXT)")
	mustExec(t, eng, "INSERT INTO emp VALUES (1, 'ada', 10), (2, 'alan', 20), (3, 'grace', 10), (4, 'bob', NULL)")
	mustExec(t, eng, "INSERT INTO dept VALUES (10, 'eng'), (20, 'ops'), (30, 'legal')")
	return eng
}

func TestInnerJoin(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng, "SELECT e.name, d.name FROM emp AS e JOIN dept AS d ON e.dept = d.id ORDER BY e.id")

	assert.DeepEqual(t, []string{"name", "name"}, res.Columns)
	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("ada"), values.NewText("eng")},
		{values.NewText("alan"), values.NewText("ops")},
		{values.NewText("grace"), values.NewText("eng")},
	}, res.Rows)
}

// bob has a NULL dept and legal has nobody in it, so neither appears: NULL = 10
// is NULL, and truth() reads that as not-true.
func TestJoinDropsNullKeysAndUnmatchedRows(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng, "SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id")
	assert.Equal(t, 3, len(res.Rows))

	res = mustExec(t, eng, "SELECT d.name FROM emp AS e JOIN dept AS d ON e.dept = d.id WHERE d.name = 'legal'")
	assert.Equal(t, 0, len(res.Rows))
}

// FROM a, b WHERE p and FROM a JOIN b ON p are the same query for an inner
// join, which is exactly why Stage F can evaluate everything above the join.
func TestCommaJoinMatchesExplicitJoin(t *testing.T) {
	eng := joinEngine(t)

	comma := mustExec(t, eng, "SELECT e.name FROM emp AS e, dept AS d WHERE e.dept = d.id ORDER BY e.id")
	explicit := mustExec(t, eng, "SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id ORDER BY e.id")

	assert.DeepEqual(t, explicit.Rows, comma.Rows)
	assert.DeepEqual(t, []string{"ada", "alan", "grace"}, texts(comma))
}

func TestCrossJoinReturnsTheProduct(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng, "SELECT e.name FROM emp AS e CROSS JOIN dept AS d")
	assert.Equal(t, 12, len(res.Rows))

	res = mustExec(t, eng, "SELECT e.name FROM emp AS e, dept AS d")
	assert.Equal(t, 12, len(res.Rows))
}

func TestThreeWayJoin(t *testing.T) {
	eng := joinEngine(t)
	mustExec(t, eng, "CREATE TABLE loc (dept INT, city TEXT)")
	mustExec(t, eng, "INSERT INTO loc VALUES (10, 'berlin'), (20, 'lisbon')")

	res := mustExec(t, eng, `SELECT e.name FROM emp AS e
		JOIN dept AS d ON e.dept = d.id
		JOIN loc AS l ON d.id = l.dept
		WHERE l.city = 'berlin' ORDER BY e.id`)

	assert.DeepEqual(t, []string{"ada", "grace"}, texts(res))
}

// Two tables with a column called name each: the qualified form resolves, the
// bare one cannot, and a qualified star takes one side.
func TestJoinColumnResolution(t *testing.T) {
	eng := joinEngine(t)

	_, err := tryExec(t, eng, "SELECT name FROM emp JOIN dept ON emp.dept = dept.id")
	assert.ErrorContains(t, err, "ambiguous")

	res := mustExec(t, eng, "SELECT dept.* FROM emp JOIN dept ON emp.dept = dept.id WHERE emp.id = 1")
	assert.DeepEqual(t, []string{"id", "name"}, res.Columns)
	assert.DeepEqual(t, [][]values.Value{
		{values.NewInteger(10), values.NewText("eng")},
	}, res.Rows)

	res = mustExec(t, eng, "SELECT emp.id, dept.id FROM emp JOIN dept ON emp.dept = dept.id WHERE emp.id = 2")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewInteger(2), values.NewInteger(20)},
	}, res.Rows)
}

func TestJoinWithOrderByAndLimit(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng, "SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id ORDER BY e.name DESC LIMIT 2")
	assert.DeepEqual(t, []string{"grace", "alan"}, texts(res))
}

// A self join is the same table twice, so the aliases are the only thing
// keeping the two scopes apart.
func TestSelfJoin(t *testing.T) {
	eng := joinEngine(t)

	res := mustExec(t, eng, "SELECT a.name FROM emp AS a JOIN emp AS b ON a.dept = b.dept WHERE a.id < b.id")
	assert.DeepEqual(t, []string{"ada"}, texts(res))
}

func TestExplainShowsBothSidesOfAJoin(t *testing.T) {
	eng := joinEngine(t)

	want := "(project e.name)\n  (filter (= e.dept d.id))\n    (inner-join)\n      (seqscan emp)\n      (seqscan dept)"
	assert.Equal(t, want, explain(t, eng, "SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id"))
}

// A single-table predicate is evaluated before the product is built, not after,
// and EXPLAIN is where that is visible.
func TestExplainShowsPredicatesPushedIntoTheScans(t *testing.T) {
	eng := joinEngine(t)

	want := strings.Join([]string{
		"(project e.name)",
		"  (filter (= e.dept d.id))",
		"    (inner-join)",
		"      (filter (= e.id 1))",
		"        (seqscan emp)",
		"      (filter (= d.name 'eng'))",
		"        (seqscan dept)",
	}, "\n")
	assert.Equal(t, want, explain(t, eng,
		"SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id WHERE e.id = 1 AND d.name = 'eng'"))
}

// The pushed predicate is the one the index chooser sees, so an index on a
// filtered column now fires underneath a join.
func TestExplainShowsAnIndexScanInsideAJoin(t *testing.T) {
	eng := joinEngine(t)
	mustExec(t, eng, "CREATE INDEX idx_dept_id ON dept (id)")

	got := explain(t, eng, "SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id WHERE d.id = 10")
	if !strings.Contains(got, "(indexscan dept using idx_dept_id (= id 10))") {
		t.Fatalf("EXPLAIN printed:\n%s\nwant an index scan on dept", got)
	}
	if !strings.Contains(got, "(seqscan emp)") {
		t.Fatalf("EXPLAIN printed:\n%s\nwant emp scanned without an index", got)
	}
}

// Placement must not change a single answer. Every join query in this file is
// re-asserted here against the rows Stage F returned.
func TestPushdownDoesNotChangeResults(t *testing.T) {
	eng := joinEngine(t)

	cases := []struct {
		sql  string
		want []string
	}{
		{"SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id WHERE d.name = 'eng' ORDER BY e.id",
			[]string{"ada", "grace"}},
		{"SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id WHERE e.id > 1 ORDER BY e.id",
			[]string{"alan", "grace"}},
		{"SELECT e.name FROM emp AS e, dept AS d WHERE e.dept = d.id AND d.name = 'ops'",
			[]string{"alan"}},
		{"SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id WHERE 1 = 1 ORDER BY e.id",
			[]string{"ada", "alan", "grace"}},
		// dept is a column of emp only, so the bare name resolves and is pushed
		{"SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id WHERE dept = 10 ORDER BY e.id",
			[]string{"ada", "grace"}},
	}
	for _, c := range cases {
		t.Run(c.sql, func(t *testing.T) {
			assert.DeepEqual(t, c.want, texts(mustExec(t, eng, c.sql)))
		})
	}
}

// An unaliased self join would now push a predicate into one copy only, so it is
// refused rather than answered wrongly.
func TestUnaliasedSelfJoinIsRejected(t *testing.T) {
	eng := joinEngine(t)

	_, err := tryExec(t, eng, "SELECT * FROM emp JOIN emp ON emp.id = emp.dept")
	assert.ErrorContains(t, err, "alias")
}

func TestRightJoinIsRejectedAtTheParser(t *testing.T) {
	toks, err := lexer.Lex("SELECT * FROM emp RIGHT JOIN dept ON emp.dept = dept.id")
	assert.NoError(t, err)
	_, err = parser.Parse(toks)
	assert.ErrorContains(t, err, "not supported")
}

// An index on a join column is not used for the join itself in Stage F, and the
// answer must not depend on whether one exists.
func TestJoinAgreesWithAndWithoutAnIndex(t *testing.T) {
	eng := joinEngine(t)

	before := texts(mustExec(t, eng, "SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id ORDER BY e.id"))
	mustExec(t, eng, "CREATE INDEX idx_dept ON dept (id)")
	after := texts(mustExec(t, eng, "SELECT e.name FROM emp AS e JOIN dept AS d ON e.dept = d.id ORDER BY e.id"))

	assert.DeepEqual(t, before, after)
	assert.DeepEqual(t, []string{"ada", "alan", "grace"}, after)
}
