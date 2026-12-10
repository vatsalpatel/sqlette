package engine_test

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/engine"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// t: (1,'a') (5,'b') (NULL,'c') (5,'d')
func aggEngine(t *testing.T) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(dbPath(t))
	assert.NoError(t, err)
	mustExec(t, eng, "CREATE TABLE t (a INT, b TEXT)")
	mustExec(t, eng, "INSERT INTO t VALUES (1, 'a'), (5, 'b'), (NULL, 'c'), (5, 'd')")
	mustExec(t, eng, "CREATE TABLE empty (a INT, b TEXT)")
	return eng
}

func TestAggregateQueries(t *testing.T) {
	eng := aggEngine(t)

	cases := []struct {
		sql     string
		columns []string
		row     []values.Value
	}{
		{"SELECT count(*) FROM t", []string{"count(*)"}, []values.Value{values.NewInteger(4)}},
		{"SELECT count(a) FROM t", []string{"count(a)"}, []values.Value{values.NewInteger(3)}},
		{"SELECT sum(a) FROM t", []string{"sum(a)"}, []values.Value{values.NewInteger(11)}},
		{"SELECT min(a), max(a) FROM t", []string{"min(a)", "max(a)"},
			[]values.Value{values.NewInteger(1), values.NewInteger(5)}},
		{"SELECT avg(a) FROM t", []string{"avg(a)"}, []values.Value{values.NewReal(11.0 / 3.0)}},
		{"SELECT count(*) AS n FROM t", []string{"n"}, []values.Value{values.NewInteger(4)}},
		{"SELECT count(*) FROM t WHERE a = 5", []string{"count(*)"}, []values.Value{values.NewInteger(2)}},
		{"SELECT max(b) FROM t", []string{"max(b)"}, []values.Value{values.NewText("d")}},
		{"SELECT sum(a) / count(*) FROM t", []string{"(/ sum(a) count(*))"},
			[]values.Value{values.NewInteger(2)}},
		{"SELECT count(*) + 1 FROM t", []string{"(+ count(*) 1)"}, []values.Value{values.NewInteger(5)}},
	}
	for _, c := range cases {
		t.Run(c.sql, func(t *testing.T) {
			res := mustExec(t, eng, c.sql)
			assert.DeepEqual(t, c.columns, res.Columns)
			assert.DeepEqual(t, [][]values.Value{c.row}, res.Rows)
		})
	}
}

// One group means one row even when nothing was read, so count is 0 and every
// other aggregate is NULL.
func TestAggregateOnAnEmptyTable(t *testing.T) {
	eng := aggEngine(t)

	res := mustExec(t, eng, "SELECT count(*), count(a), sum(a), avg(a), min(a), max(a) FROM empty")

	assert.DeepEqual(t, [][]values.Value{{
		values.NewInteger(0),
		values.NewInteger(0),
		values.NewNull(),
		values.NewNull(),
		values.NewNull(),
		values.NewNull(),
	}}, res.Rows)
}

// A WHERE that matches nothing is the same case reached a different way.
func TestAggregateWithNoMatchingRows(t *testing.T) {
	eng := aggEngine(t)

	res := mustExec(t, eng, "SELECT count(*), sum(a) FROM t WHERE a = 99")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewInteger(0), values.NewNull()},
	}, res.Rows)
}

// The same call twice shares one accumulator and one slot.
func TestRepeatedAggregateIsComputedOnce(t *testing.T) {
	eng := aggEngine(t)

	res := mustExec(t, eng, "SELECT count(*), count(*) FROM t")
	assert.DeepEqual(t, [][]values.Value{
		{values.NewInteger(4), values.NewInteger(4)},
	}, res.Rows)
}

func TestAggregateWithNoFrom(t *testing.T) {
	eng := aggEngine(t)

	res := mustExec(t, eng, "SELECT count(*)")
	assert.DeepEqual(t, [][]values.Value{{values.NewInteger(1)}}, res.Rows)
}

// Without GROUP BY, every select-list item has to be an aggregate. SQLite picks
// a value from an arbitrary row instead; sqlette refuses.
func TestBareColumnBesideAnAggregate(t *testing.T) {
	eng := aggEngine(t)

	_, err := tryExec(t, eng, "SELECT a, count(*) FROM t")
	assert.ErrorContains(t, err, "must appear")

	_, err = tryExec(t, eng, "SELECT a + count(*) FROM t")
	assert.ErrorContains(t, err, "must appear")

	_, err = tryExec(t, eng, "SELECT *, count(*) FROM t")
	assert.ErrorContains(t, err, "*")
}

// An aggregate in WHERE is never rewritten, so it reaches validate and is
// reported as misuse rather than as an unknown function.
func TestAggregateInWhereIsRefused(t *testing.T) {
	eng := aggEngine(t)

	_, err := tryExec(t, eng, "SELECT a FROM t WHERE count(*) > 1")
	assert.ErrorContains(t, err, "aggregate function")
	assert.ErrorContains(t, err, "count")
}

func TestUnknownFunctionIsStillRefusedByName(t *testing.T) {
	eng := aggEngine(t)

	_, err := tryExec(t, eng, "SELECT nosuchfunc(a) FROM t")
	assert.ErrorContains(t, err, "unknown function nosuchfunc")
}

func TestAggregateArityErrors(t *testing.T) {
	eng := aggEngine(t)

	for _, sql := range []string{
		"SELECT sum() FROM t",
		"SELECT sum(a, b) FROM t",
		"SELECT sum(*) FROM t",
		"SELECT max(*) FROM t",
	} {
		t.Run(sql, func(t *testing.T) {
			if _, err := tryExec(t, eng, sql); err == nil {
				t.Fatalf("%q should not plan", sql)
			}
		})
	}
}

// count(*) over a join counts pairs, which is the first thing anyone checks
// after the two stages meet.
func TestAggregateOverAJoin(t *testing.T) {
	eng := aggEngine(t)
	mustExec(t, eng, "CREATE TABLE u (a INT)")
	mustExec(t, eng, "INSERT INTO u VALUES (5), (5)")

	res := mustExec(t, eng, "SELECT count(*) FROM t JOIN u ON t.a = u.a")
	assert.DeepEqual(t, [][]values.Value{{values.NewInteger(4)}}, res.Rows)
}

func TestExplainShowsTheAggregate(t *testing.T) {
	eng := aggEngine(t)

	want := "(project count(*) sum(a))\n  (aggregate count(*) sum(a))\n    (seqscan t)"
	assert.Equal(t, want, explain(t, eng, "SELECT count(*), sum(a) FROM t"))
}

// An index changes the access path under the aggregate and must not change the
// number it produces.
func TestAggregateAgreesWithAndWithoutAnIndex(t *testing.T) {
	eng := aggEngine(t)

	before := mustExec(t, eng, "SELECT count(*), sum(a) FROM t WHERE a > 0")
	mustExec(t, eng, "CREATE INDEX idx_a ON t (a)")
	after := mustExec(t, eng, "SELECT count(*), sum(a) FROM t WHERE a > 0")

	assert.DeepEqual(t, before.Rows, after.Rows)
	assert.DeepEqual(t, [][]values.Value{
		{values.NewInteger(3), values.NewInteger(11)},
	}, after.Rows)
}
