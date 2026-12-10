package engine_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/engine"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// sales: (eng,10) (ops,20) (eng,30) (eng,NULL) (NULL,5)
func groupEngine(t *testing.T) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(dbPath(t))
	assert.NoError(t, err)
	mustExec(t, eng, "CREATE TABLE sales (dept TEXT, amount INT)")
	mustExec(t, eng, `INSERT INTO sales VALUES
		('eng', 10), ('ops', 20), ('eng', 30), ('eng', NULL), (NULL, 5)`)
	return eng
}

func TestGroupByWithAggregates(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT dept, count(*), count(amount), sum(amount) FROM sales GROUP BY dept")

	assert.DeepEqual(t, []string{"dept", "count(*)", "count(amount)", "sum(amount)"}, res.Columns)
	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("eng"), values.NewInteger(3), values.NewInteger(2), values.NewInteger(40)},
		{values.NewText("ops"), values.NewInteger(1), values.NewInteger(1), values.NewInteger(20)},
		{values.NewNull(), values.NewInteger(1), values.NewInteger(1), values.NewInteger(5)},
	}, res.Rows)
}

// GROUP BY with no aggregate is a distinct.
func TestGroupByAsADistinct(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT dept FROM sales GROUP BY dept")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("eng")},
		{values.NewText("ops")},
		{values.NewNull()},
	}, res.Rows)
}

func TestGroupByTwoColumns(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT dept, amount, count(*) FROM sales GROUP BY dept, amount")
	assert.Equal(t, 5, len(res.Rows))
}

// amounts 10, 20, 30, NULL, 5 reduce to 10, 0, 10, NULL, 5, so four groups.
func TestGroupByAnExpression(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT amount % 20, count(*) FROM sales GROUP BY amount % 20")
	assert.DeepEqual(t, []string{"(% amount 20)", "count(*)"}, res.Columns)
	assert.DeepEqual(t, [][]values.Value{
		{values.NewInteger(10), values.NewInteger(2)},
		{values.NewInteger(0), values.NewInteger(1)},
		{values.NewNull(), values.NewInteger(1)},
		{values.NewInteger(5), values.NewInteger(1)},
	}, res.Rows)
}

// A grouped query over an empty table returns nothing, while the ungrouped form
// of the same query still returns one row.
func TestGroupByOnAnEmptyTable(t *testing.T) {
	eng := groupEngine(t)
	mustExec(t, eng, "CREATE TABLE empty (a INT)")

	res := mustExec(t, eng, "SELECT a, count(*) FROM empty GROUP BY a")
	assert.Equal(t, 0, len(res.Rows))

	res = mustExec(t, eng, "SELECT count(*) FROM empty")
	assert.DeepEqual(t, [][]values.Value{{values.NewInteger(0)}}, res.Rows)
}

// WHERE runs below the aggregate, so it removes rows before they are grouped.
func TestWhereRunsBeforeGrouping(t *testing.T) {
	eng := groupEngine(t)

	res := mustExec(t, eng, "SELECT dept, count(*) FROM sales WHERE amount > 15 GROUP BY dept")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("ops"), values.NewInteger(1)},
		{values.NewText("eng"), values.NewInteger(1)},
	}, res.Rows)
}

func TestUngroupedColumnIsRejected(t *testing.T) {
	eng := groupEngine(t)

	_, err := tryExec(t, eng, "SELECT dept, amount, count(*) FROM sales GROUP BY dept")
	assert.ErrorContains(t, err, "must appear")

	_, err = tryExec(t, eng, "SELECT *, count(*) FROM sales GROUP BY dept")
	assert.ErrorContains(t, err, "*")
}

func TestGroupByUnknownColumn(t *testing.T) {
	eng := groupEngine(t)

	_, err := tryExec(t, eng, "SELECT count(*) FROM sales GROUP BY nosuch")
	assert.ErrorContains(t, err, "nosuch")
}

// 1 and 1.0 land in one group, and the group reports the value from the row
// that created it. This is the documented divergence candidate, so it is pinned.
func TestIntegerAndRealKeysShareAGroup(t *testing.T) {
	eng := groupEngine(t)
	mustExec(t, eng, "CREATE TABLE mixed (k REAL)")
	mustExec(t, eng, "INSERT INTO mixed VALUES (1.0), (1), (1.5)")

	res := mustExec(t, eng, "SELECT k, count(*) FROM mixed GROUP BY k")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewReal(1.0), values.NewInteger(2)},
		{values.NewReal(1.5), values.NewInteger(1)},
	}, res.Rows)
}

func TestGroupByOverAJoin(t *testing.T) {
	eng := groupEngine(t)
	mustExec(t, eng, "CREATE TABLE loc (dept TEXT, city TEXT)")
	mustExec(t, eng, "INSERT INTO loc VALUES ('eng', 'berlin'), ('ops', 'lisbon')")

	res := mustExec(t, eng, `SELECT l.city, count(*), sum(s.amount) FROM sales AS s
		JOIN loc AS l ON s.dept = l.dept GROUP BY l.city`)

	assert.DeepEqual(t, [][]values.Value{
		{values.NewText("berlin"), values.NewInteger(3), values.NewInteger(40)},
		{values.NewText("lisbon"), values.NewInteger(1), values.NewInteger(20)},
	}, res.Rows)
}

func TestExplainShowsTheGroupKeys(t *testing.T) {
	eng := groupEngine(t)

	want := "(project dept count(*))\n  (aggregate (group dept) count(*))\n    (seqscan sales)"
	assert.Equal(t, want, explain(t, eng, "SELECT dept, count(*) FROM sales GROUP BY dept"))
}

// Groups come out in first-seen order, which is the order the access path
// delivered rows in, so adding an index reorders the groups without changing
// them. The rows have to be compared as a set, and a caller who needs an order
// has to ask for one.
func TestGroupByAgreesWithAndWithoutAnIndexAsASet(t *testing.T) {
	eng := groupEngine(t)

	before := renderSorted(mustExec(t, eng, "SELECT dept, count(*) FROM sales WHERE amount > 0 GROUP BY dept"))
	mustExec(t, eng, "CREATE INDEX idx_amount ON sales (amount)")
	after := renderSorted(mustExec(t, eng, "SELECT dept, count(*) FROM sales WHERE amount > 0 GROUP BY dept"))

	assert.DeepEqual(t, before, after)
	assert.DeepEqual(t, []string{"NULL|1", "eng|2", "ops|1"}, after)
}

func renderSorted(res *engine.Result) []string {
	out := make([]string, len(res.Rows))
	for i, row := range res.Rows {
		cells := make([]string, len(row))
		for j, v := range row {
			if v.Type == values.Text {
				cells[j] = v.Text
				continue
			}
			cells[j] = v.String()
		}
		out[i] = strings.Join(cells, "|")
	}
	slices.Sort(out)
	return out
}
