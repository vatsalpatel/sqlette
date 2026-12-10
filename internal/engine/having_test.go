package engine_test

import (
	"strings"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/engine"
	"github.com/vatsalpatel/sqlette/internal/values"
)

func TestHavingFiltersGroups(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT dept, count(*) FROM sales GROUP BY dept HAVING count(*) > 1")

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("eng"), values.NewInteger(3)},
	}, res.Rows)
}

// HAVING can name an aggregate the select list never mentions.
func TestHavingOnAnUnselectedAggregate(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT dept FROM sales GROUP BY dept HAVING sum(amount) > 10")

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("eng")},
		{values.NewText("ops")},
	}, res.Rows)
}

// With no GROUP BY the whole input is one group, so HAVING either keeps that
// row or returns nothing.
func TestHavingWithoutGroupBy(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT count(*) FROM sales HAVING count(*) > 1")
	assert.DeepEqual(t, [][]values.Value{{values.NewInteger(5)}}, res.Rows)

	res = mustExec(t, eng, "SELECT count(*) FROM sales HAVING count(*) > 99")
	assert.Equal(t, 0, len(res.Rows))
}

// An empty table has no groups, so HAVING has nothing to filter either way.
func TestHavingOnAnEmptyTable(t *testing.T) {
	eng := groupEngine(t)
	mustExec(t, eng, "CREATE TABLE empty (a INT)")

	res := mustExec(t, eng, "SELECT a, count(*) FROM empty GROUP BY a HAVING count(*) > 0")
	assert.Equal(t, 0, len(res.Rows))

	res = mustExec(t, eng, "SELECT count(*) FROM empty HAVING count(*) = 0")
	assert.DeepEqual(t, [][]values.Value{{values.NewInteger(0)}}, res.Rows)
}

// WHERE removes rows before grouping, HAVING removes groups after. Both in one
// query, each doing its own job.
func TestWhereAndHavingTogether(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng,
		"SELECT dept, count(*) FROM sales WHERE amount > 5 GROUP BY dept HAVING count(*) > 1")

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("eng"), values.NewInteger(2)},
	}, res.Rows)
}

func TestOrderByAnAggregate(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT dept, count(*) FROM sales GROUP BY dept ORDER BY count(*) DESC, dept")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("eng"), values.NewInteger(3)},
		{values.NewNull(), values.NewInteger(1)},
		{values.NewText("ops"), values.NewInteger(1)},
	}, res.Rows)

	res = mustExec(t, eng, "SELECT dept, count(*) FROM sales GROUP BY dept ORDER BY count(*) DESC LIMIT 1")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("eng"), values.NewInteger(3)},
	}, res.Rows)
}

// ORDER BY an aggregate that is not selected, by ordinal, and by alias.
func TestOrderByAggregateForms(t *testing.T) {
	eng := groupEngine(t)

	byUnselected := mustExec(t, eng, "SELECT dept FROM sales GROUP BY dept ORDER BY sum(amount) DESC")
	assert.DeepEqual(t, []string{"eng", "ops", "NULL"}, deptNames(byUnselected))

	byOrdinal := mustExec(t, eng, "SELECT dept, count(*) FROM sales GROUP BY dept ORDER BY 2 DESC, 1")
	assert.Equal(t, 3, len(byOrdinal.Rows))
	assert.DeepEqual(t, []values.Value{values.NewText("eng"), values.NewInteger(3)}, byOrdinal.Rows[0])

	byAlias := mustExec(t, eng, "SELECT dept, count(*) AS n FROM sales GROUP BY dept ORDER BY n DESC")
	assert.DeepEqual(t, []values.Value{values.NewText("eng"), values.NewInteger(3)}, byAlias.Rows[0])
}

func deptNames(res *engine.Result) []string {
	out := make([]string, len(res.Rows))
	for i, row := range res.Rows {
		if row[0].Type == values.Null {
			out[i] = "NULL"
			continue
		}
		out[i] = row[0].Text
	}
	return out
}

// The whole pipeline in one statement, every level doing something.
func TestFullPipeline(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, `SELECT dept, count(*) AS n FROM sales
		WHERE amount > 0
		GROUP BY dept
		HAVING count(*) >= 1
		ORDER BY n DESC, dept
		LIMIT 2 OFFSET 1`)

	assert.DeepEqual(t, []string{"dept", "n"}, res.Columns)
	assert.DeepEqual(t, [][]values.Value{
		{values.NewNull(), values.NewInteger(1)},
		{values.NewText("ops"), values.NewInteger(1)},
	}, res.Rows)
}

func TestExplainShowsTheFullPipeline(t *testing.T) {
	eng := groupEngine(t)

	want := strings.Join([]string{
		"(limit 2)",
		"  (project dept count(*))",
		"    (sort (desc count(*)))",
		"      (filter (> count(*) 1))",
		"        (aggregate (group dept) count(*))",
		"          (filter (> amount 0))",
		"            (seqscan sales)",
	}, "\n")
	assert.Equal(t, want, explain(t, eng, `SELECT dept, count(*) FROM sales
		WHERE amount > 0 GROUP BY dept HAVING count(*) > 1 ORDER BY count(*) DESC LIMIT 2`))
}

func TestBareColumnInHavingOrOrderBy(t *testing.T) {
	eng := groupEngine(t)

	_, err := tryExec(t, eng, "SELECT dept, count(*) FROM sales GROUP BY dept HAVING amount > 1")
	assert.ErrorContains(t, err, "must appear")

	_, err = tryExec(t, eng, "SELECT dept, count(*) FROM sales GROUP BY dept ORDER BY amount")
	assert.ErrorContains(t, err, "must appear")

	_, err = tryExec(t, eng, "SELECT count(*) FROM sales ORDER BY amount")
	assert.ErrorContains(t, err, "must appear")
}

// HAVING forces aggregation, so the select list has to be aggregate-shaped.
// SQLite allows this query and treats HAVING like a WHERE; sqlette refuses.
func TestHavingWithoutAggregatesIsRefused(t *testing.T) {
	eng := groupEngine(t)

	_, err := tryExec(t, eng, "SELECT dept FROM sales HAVING amount > 1")
	assert.ErrorContains(t, err, "must appear")
}

func TestHavingOverAJoin(t *testing.T) {
	eng := groupEngine(t)
	mustExec(t, eng, "CREATE TABLE loc (dept TEXT, city TEXT)")
	mustExec(t, eng, "INSERT INTO loc VALUES ('eng', 'berlin'), ('ops', 'lisbon')")

	res := mustExec(t, eng, `SELECT l.city, count(*) FROM sales AS s
		JOIN loc AS l ON s.dept = l.dept
		GROUP BY l.city HAVING count(*) > 1`)

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("berlin"), values.NewInteger(3)},
	}, res.Rows)
}

func TestHavingAgreesWithAndWithoutAnIndex(t *testing.T) {
	eng := groupEngine(t)

	before := mustExec(t, eng,
		"SELECT dept, count(*) FROM sales WHERE amount > 0 GROUP BY dept HAVING count(*) > 1 ORDER BY dept")
	mustExec(t, eng, "CREATE INDEX idx_amount ON sales (amount)")
	after := mustExec(t, eng,
		"SELECT dept, count(*) FROM sales WHERE amount > 0 GROUP BY dept HAVING count(*) > 1 ORDER BY dept")

	assert.DeepEqual(t, before.Rows, after.Rows)
}
