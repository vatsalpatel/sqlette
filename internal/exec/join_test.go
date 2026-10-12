package exec

import (
	"path/filepath"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/storage"
	"github.com/vatsalpatel/sqlette/internal/token"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// Two tables that share a column name, because that is the case a single
// catalog table could never describe and the reason the scope exists.
func newJoinStore(t *testing.T, left, right []storage.Row) *storage.Store {
	t.Helper()
	s, err := storage.Open(filepath.Join(t.TempDir(), "test.db"))
	assert.NoError(t, err)

	a, err := s.CreateTable("a")
	assert.NoError(t, err)
	for _, r := range left {
		_, err := a.Insert(r)
		assert.NoError(t, err)
	}

	b, err := s.CreateTable("b")
	assert.NoError(t, err)
	for _, r := range right {
		_, err := b.Insert(r)
		assert.NoError(t, err)
	}
	return s
}

func scanA() *plan.SeqScan { return &plan.SeqScan{Table: "a", Columns: []string{"id", "label"}} }
func scanB() *plan.SeqScan { return &plan.SeqScan{Table: "b", Columns: []string{"id", "tag"}} }

func joinNode(left, right plan.Node) *plan.Join {
	return &plan.Join{Left: left, Right: right, Type: ast.CrossJoin}
}

var leftRows = []storage.Row{
	{values.NewInteger(1), values.NewText("one")},
	{values.NewInteger(2), values.NewText("two")},
}

var rightRows = []storage.Row{
	{values.NewInteger(10), values.NewText("ten")},
	{values.NewInteger(20), values.NewText("twenty")},
	{values.NewInteger(30), values.NewText("thirty")},
}

func pairs(rows []storage.Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r[1].Text + "/" + r[3].Text
	}
	return out
}

// Every left row paired with every right row, in that nesting order, with the
// left side's columns first.
func TestNestedLoopProducesTheFullProduct(t *testing.T) {
	s := newJoinStore(t, leftRows, rightRows)

	rows := runPlan(t, joinNode(scanA(), scanB()), s)

	assert.Equal(t, 6, len(rows))
	assert.DeepEqual(t, []string{
		"one/ten", "one/twenty", "one/thirty",
		"two/ten", "two/twenty", "two/thirty",
	}, pairs(rows))
	assert.DeepEqual(t, storage.Row{
		values.NewInteger(1), values.NewText("one"),
		values.NewInteger(10), values.NewText("ten"),
	}, rows[0])
}

// The joined scope is the left's columns followed by the right's, which is what
// makes a.id and b.id addressable and a bare id ambiguous.
func TestJoinScopeIsBothSidesInOrder(t *testing.T) {
	s := newJoinStore(t, leftRows, rightRows)

	_, scope, err := Build(joinNode(scanA(), scanB()), s)
	assert.NoError(t, err)
	assert.DeepEqual(t, Scope{
		{Table: "a", Name: "id"},
		{Table: "a", Name: "label"},
		{Table: "b", Name: "id"},
		{Table: "b", Name: "tag"},
	}, scope)
}

func TestBareAmbiguousColumnOverAJoin(t *testing.T) {
	s := newJoinStore(t, leftRows, rightRows)

	_, _, err := Build(&plan.Filter{
		Input:     joinNode(scanA(), scanB()),
		Predicate: bin(token.EQ, col("id"), intLit("1")),
	}, s)
	assert.ErrorContains(t, err, "ambiguous")

	_, _, err = Build(&plan.Filter{
		Input:     joinNode(scanA(), scanB()),
		Predicate: bin(token.EQ, &ast.ColumnRef{Table: "b", Name: "id"}, intLit("10")),
	}, s)
	assert.NoError(t, err)
}

// The output row has to be a fresh slice. Appending onto the left row writes
// into the left operator's own backing array whenever it has spare capacity,
// and the damage shows up in a row that was already returned.
func TestJoinRowsDoNotShareBackingArrays(t *testing.T) {
	s := newJoinStore(t, leftRows, rightRows)

	rows := runPlan(t, joinNode(scanA(), scanB()), s)
	for i, r := range rows {
		if len(r) != 4 {
			t.Fatalf("row %d has width %d, want 4", i, len(r))
		}
	}
	// re-check the first row after every later row has been built
	assert.DeepEqual(t, storage.Row{
		values.NewInteger(1), values.NewText("one"),
		values.NewInteger(10), values.NewText("ten"),
	}, rows[0])
	assert.DeepEqual(t, storage.Row{
		values.NewInteger(2), values.NewText("two"),
		values.NewInteger(30), values.NewText("thirty"),
	}, rows[5])
}

// The inner side is opened once per outer row. Anything that only works the
// first time through produces one outer row's worth of output and stops.
func TestJoinRescansTheInnerSide(t *testing.T) {
	s := newJoinStore(t, leftRows, rightRows)

	op, _, err := Build(joinNode(scanA(), scanB()), s)
	assert.NoError(t, err)

	for range 3 {
		assert.Equal(t, 6, len(drain(t, op)))
	}
}

func TestJoinWithAnEmptySide(t *testing.T) {
	s := newJoinStore(t, nil, rightRows)
	assert.Equal(t, 0, len(runPlan(t, joinNode(scanA(), scanB()), s)))

	s = newJoinStore(t, leftRows, nil)
	assert.Equal(t, 0, len(runPlan(t, joinNode(scanA(), scanB()), s)))
}

func TestThreeWayJoinIsLeftDeep(t *testing.T) {
	s := newJoinStore(t, leftRows, rightRows)

	rows := runPlan(t, joinNode(joinNode(scanA(), scanB()), scanA()), s)

	assert.Equal(t, 12, len(rows))
	assert.Equal(t, 6, len(rows[0]))
}
