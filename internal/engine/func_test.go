package engine_test

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/engine"
)

func funcEngine(t *testing.T) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(dbPath(t))
	assert.NoError(t, err)
	mustExec(t, eng, "CREATE TABLE t (a INT, b TEXT)")
	mustExec(t, eng, "INSERT INTO t VALUES (1, 'x'), (2, 'y')")
	return eng
}

// A name outside the aggregate set is refused by the rewrite, by name, before
// a plan exists.
func TestUnknownFunctionsAreRefusedByName(t *testing.T) {
	eng := funcEngine(t)

	for _, sql := range []string{
		"SELECT nosuchfunc(a) FROM t",
		"SELECT length(b) FROM t",
		"SELECT abs(a) + 1 FROM t",
		"SELECT nosuchfunc()",
	} {
		t.Run(sql, func(t *testing.T) {
			_, err := tryExec(t, eng, sql)
			assert.ErrorContains(t, err, "unknown function")
		})
	}
}

// An aggregate is only rewritten in the select list, so one that appears
// anywhere else reaches validate and is reported as misuse. Each of these is a
// clause the rewrite never visits.
func TestAggregatesOutsideTheSelectList(t *testing.T) {
	eng := funcEngine(t)
	mustExec(t, eng, "CREATE TABLE u (a INT)")

	cases := []string{
		"SELECT a FROM t WHERE count(*) > 1",
		"SELECT a FROM t WHERE sum(a) > 1",
		"SELECT a FROM t ORDER BY min(a)",
		"SELECT t.a FROM t LEFT JOIN u ON t.a = max(u.a)",
	}
	for _, sql := range cases {
		t.Run(sql, func(t *testing.T) {
			_, err := tryExec(t, eng, sql)
			assert.ErrorContains(t, err, "aggregate function")
		})
	}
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
