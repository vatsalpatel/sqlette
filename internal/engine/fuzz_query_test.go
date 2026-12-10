package engine_test

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/engine"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// An index changes which access path runs and must never change the answer.
// Hand-written tests cover the shapes someone thought of; this covers the ones
// nobody did, by generating queries and running each against two engines over
// identical data, one indexed and one not.
//
// There is no DROP INDEX in M7, so the unindexed side is a second database
// built from the same statements minus the CREATE INDEX lines.
const fuzzData = `
INSERT INTO a VALUES (1, 10, 'x');
INSERT INTO a VALUES (2, 20, 'y');
INSERT INTO a VALUES (3, 10, 'z');
INSERT INTO a VALUES (4, NULL, 'x');
INSERT INTO a VALUES (5, 30, NULL);
INSERT INTO a VALUES (6, 20, 'y');
INSERT INTO b VALUES (1, 'red');
INSERT INTO b VALUES (2, 'blue');
INSERT INTO b VALUES (3, 'red');
INSERT INTO b VALUES (9, 'green');
INSERT INTO c VALUES (10, 'low');
INSERT INTO c VALUES (20, 'mid');
INSERT INTO c VALUES (30, 'high');
`

func fuzzEngine(t *testing.T, withIndexes bool) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(dbPath(t))
	assert.NoError(t, err)

	mustExec(t, eng, "CREATE TABLE a (id INT, n INT, t TEXT)")
	mustExec(t, eng, "CREATE TABLE b (aid INT, tag TEXT)")
	mustExec(t, eng, "CREATE TABLE c (n INT, label TEXT)")
	for _, stmt := range strings.Split(fuzzData, ";") {
		if s := strings.TrimSpace(stmt); s != "" {
			mustExec(t, eng, s)
		}
	}
	if withIndexes {
		mustExec(t, eng, "CREATE INDEX idx_a_n ON a (n)")
		mustExec(t, eng, "CREATE INDEX idx_a_id ON a (id)")
		mustExec(t, eng, "CREATE INDEX idx_b_aid ON b (aid)")
		mustExec(t, eng, "CREATE INDEX idx_c_n ON c (n)")
	}
	return eng
}

func render(res *engine.Result, ordered bool) string {
	rows := make([]string, len(res.Rows))
	for i, row := range res.Rows {
		cells := make([]string, len(row))
		for j, v := range row {
			if v.Type == values.Text {
				cells[j] = v.Text
				continue
			}
			cells[j] = v.String()
		}
		rows[i] = strings.Join(cells, "|")
	}
	if !ordered {
		slices.Sort(rows)
	}
	return strings.Join(rows, "\n")
}

// Every generated shape is one sqlette answers the same way SQLite would, so a
// disagreement is always an access-path bug rather than a known divergence.
func generateQuery(r *rand.Rand) string {
	ops := []string{"=", "<>", "<", "<=", ">", ">="}
	op := func() string { return ops[r.Intn(len(ops))] }
	num := func() int { return []int{0, 10, 20, 30, 99}[r.Intn(5)] }
	txt := func() string { return []string{"x", "y", "z", "q"}[r.Intn(4)] }

	pred := func(table string) string {
		switch r.Intn(5) {
		case 0:
			return fmt.Sprintf("%s.n %s %d", table, op(), num())
		case 1:
			return fmt.Sprintf("%s.id %s %d", table, op(), num())
		case 2:
			return fmt.Sprintf("%s.t = '%s'", table, txt())
		case 3:
			return fmt.Sprintf("%s.n IS NULL", table)
		default:
			return fmt.Sprintf("%s.n %s %d AND %s.t = '%s'", table, op(), num(), table, txt())
		}
	}

	switch r.Intn(7) {
	case 0:
		return fmt.Sprintf("SELECT a.id, a.n, a.t FROM a WHERE %s ORDER BY a.id", pred("a"))
	case 1:
		return fmt.Sprintf("SELECT a.id FROM a WHERE %s ORDER BY a.n DESC, a.id LIMIT %d",
			pred("a"), r.Intn(4))
	case 2:
		return fmt.Sprintf(
			"SELECT a.id, b.tag FROM a JOIN b ON a.id = b.aid WHERE %s ORDER BY a.id, b.tag",
			pred("a"))
	case 3:
		return fmt.Sprintf(
			"SELECT a.id, b.tag FROM a LEFT JOIN b ON a.id = b.aid WHERE %s ORDER BY a.id, b.tag",
			pred("a"))
	case 4:
		return fmt.Sprintf("SELECT a.n, count(*), sum(a.id) FROM a WHERE %s GROUP BY a.n ORDER BY a.n",
			pred("a"))
	case 5:
		return fmt.Sprintf(
			"SELECT a.t, count(*) FROM a WHERE %s GROUP BY a.t HAVING count(*) >= %d ORDER BY a.t",
			pred("a"), r.Intn(3))
	default:
		return fmt.Sprintf(
			"SELECT c.label, count(*) FROM a JOIN c ON a.n = c.n WHERE %s GROUP BY c.label ORDER BY c.label",
			pred("a"))
	}
}

func TestRandomQueriesAgreeAcrossAccessPaths(t *testing.T) {
	indexed := fuzzEngine(t, true)
	plain := fuzzEngine(t, false)

	r := rand.New(rand.NewSource(20261210))
	for i := range 400 {
		sql := generateQuery(r)
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			withIx, err := tryExec(t, indexed, sql)
			if err != nil {
				t.Fatalf("%s\n  indexed engine: %v", sql, err)
			}
			without, err := tryExec(t, plain, sql)
			if err != nil {
				t.Fatalf("%s\n  unindexed engine: %v", sql, err)
			}

			ordered := strings.Contains(sql, "ORDER BY")
			a := render(withIx, ordered)
			b := render(without, ordered)
			if a != b {
				t.Errorf("%s\n  with indexes:\n%s\n  without:\n%s",
					sql, indentBlock(a), indentBlock(b))
			}
		})
	}
}
