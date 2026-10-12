package engine_test

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/engine"
)

// Stage I is syntax only: every function call parses and every one of them is
// refused when the plan is built, by name, wherever it appears.
func funcEngine(t *testing.T) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(dbPath(t))
	assert.NoError(t, err)
	mustExec(t, eng, "CREATE TABLE t (a INT, b TEXT)")
	mustExec(t, eng, "INSERT INTO t VALUES (1, 'x'), (2, 'y')")
	return eng
}

func TestFunctionCallsAreRefusedByName(t *testing.T) {
	eng := funcEngine(t)

	cases := []struct {
		sql  string
		want string
	}{
		{"SELECT count(*) FROM t", "count"},
		{"SELECT sum(a) FROM t", "sum"},
		{"SELECT a, max(a) FROM t", "max"},
		{"SELECT nosuchfunc(a) FROM t", "nosuchfunc"},
		{"SELECT a FROM t WHERE sum(a) > 1", "sum"},
		{"SELECT a FROM t ORDER BY min(a)", "min"},
		{"SELECT a + count(*) FROM t", "count"},
		{"SELECT count(*)", "count"},
	}
	for _, c := range cases {
		t.Run(c.sql, func(t *testing.T) {
			_, err := tryExec(t, eng, c.sql)
			assert.ErrorContains(t, err, "unknown function")
			assert.ErrorContains(t, err, c.want)
		})
	}
}

// The refusal has to happen when the plan is built, not when the first row
// arrives, or an empty table would answer a query it cannot actually run.
func TestFunctionCallsAreRefusedOnAnEmptyTable(t *testing.T) {
	eng := funcEngine(t)
	mustExec(t, eng, "CREATE TABLE empty (a INT)")

	_, err := tryExec(t, eng, "SELECT count(*) FROM empty")
	assert.ErrorContains(t, err, "unknown function")

	_, err = tryExec(t, eng, "SELECT a FROM empty WHERE max(a) > 1")
	assert.ErrorContains(t, err, "unknown function")
}

func TestFunctionCallInAJoinCondition(t *testing.T) {
	eng := funcEngine(t)
	mustExec(t, eng, "CREATE TABLE u (a INT)")

	_, err := tryExec(t, eng, "SELECT t.a FROM t LEFT JOIN u ON t.a = max(u.a)")
	assert.ErrorContains(t, err, "unknown function")
}

// A call cannot stand in for a LIMIT, which is checked earlier and separately.
func TestFunctionCallAsALimit(t *testing.T) {
	eng := funcEngine(t)

	_, err := tryExec(t, eng, "SELECT a FROM t LIMIT count(*)")
	assert.ErrorContains(t, err, "integer literal")
}

// Nothing about ordinary queries changed: an identifier followed by a paren is
// a call, everything else is still a column.
func TestOrdinaryQueriesStillWork(t *testing.T) {
	eng := funcEngine(t)

	res := mustExec(t, eng, "SELECT a, b FROM t WHERE a > 1")
	assert.DeepEqual(t, []string{"y"}, []string{res.Rows[0][1].Text})
}
