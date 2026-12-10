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

// Cost measured in pages touched rather than wall clock, the same way the M6
// index proof did it: a page count is a structural claim that holds on any
// machine, while a duration measures the machine.
func newCostStore(t *testing.T, left, right int, index bool) *storage.Store {
	t.Helper()
	s, err := storage.Open(filepath.Join(t.TempDir(), "cost.db"))
	assert.NoError(t, err)

	a, err := s.CreateTable("a")
	assert.NoError(t, err)
	for i := range left {
		_, err := a.Insert(storage.Row{values.NewInteger(int64(i)), values.NewText("l")})
		assert.NoError(t, err)
	}

	b, err := s.CreateTable("b")
	assert.NoError(t, err)
	for i := range right {
		_, err := b.Insert(storage.Row{values.NewInteger(int64(i)), values.NewText("r")})
		assert.NoError(t, err)
	}

	if index {
		ix, err := s.CreateIndex("idx_b_id", []int{0}, false)
		assert.NoError(t, err)
		assert.NoError(t, b.BuildIndex(ix))
	}
	return s
}

func countRows(t *testing.T, op Operator) int {
	t.Helper()
	return len(drain(t, op))
}

// A nested loop reopens the inner side once per outer row, so the pages it
// touches grow with the product. The number is the case for index-nested-loop
// joins in M9 rather than a regression to fix here.
func TestJoinCostGrowsWithTheProduct(t *testing.T) {
	const n = 200

	s := newCostStore(t, n, n, false)
	node := &plan.Filter{
		Input: joinNode(scanA(), scanB()),
		Predicate: bin(token.EQ,
			&ast.ColumnRef{Table: "a", Name: "id"},
			&ast.ColumnRef{Table: "b", Name: "id"},
		),
	}

	op, _, err := Build(node, s)
	assert.NoError(t, err)

	s.ResetReads()
	matched := countRows(t, op)
	joinPages := s.Reads()

	s.ResetReads()
	scan, _, err := Build(scanB(), s)
	assert.NoError(t, err)
	scanned := countRows(t, scan)
	scanPages := s.Reads()

	assert.Equal(t, n, matched)
	assert.Equal(t, n, scanned)

	t.Logf("%d x %d join: %d pages, one scan of b: %d pages (%.0fx)",
		n, n, joinPages, scanPages, float64(joinPages)/float64(scanPages))

	// the inner side is re-read per outer row, so the join cost is a multiple
	// of a single scan rather than a constant above it
	if joinPages < scanPages*n/2 {
		t.Errorf("join touched %d pages, want roughly %d scans of b (%d pages)",
			joinPages, n, scanPages*n)
	}
}

// An index on the join key changes nothing in M7: a two-table predicate cannot
// become a bound, because the bound would have to reference the outer row.
// This test exists to document that, so the day it starts failing is the day
// index-nested-loop joins landed.
func TestAnIndexDoesNotHelpAJoinYet(t *testing.T) {
	const n = 100

	measure := func(index bool) (int, int) {
		s := newCostStore(t, n, n, index)
		node := &plan.Filter{
			Input: joinNode(scanA(), scanB()),
			Predicate: bin(token.EQ,
				&ast.ColumnRef{Table: "a", Name: "id"},
				&ast.ColumnRef{Table: "b", Name: "id"},
			),
		}
		op, _, err := Build(node, s)
		assert.NoError(t, err)
		s.ResetReads()
		rows := countRows(t, op)
		return rows, s.Reads()
	}

	withoutRows, withoutPages := measure(false)
	withRows, withPages := measure(true)

	assert.Equal(t, withoutRows, withRows)
	t.Logf("join pages: %d without an index, %d with one", withoutPages, withPages)

	if withPages < withoutPages/2 {
		t.Errorf("the index cut join pages from %d to %d, so a join is now using one",
			withoutPages, withPages)
	}
}

// The sort materializes every row with no spill to disk. This is the assertion
// that a large sort completes and returns its input in order; the memory ceiling
// is a documented limit, not a tested one.
func TestLargeSortCompletes(t *testing.T) {
	const n = 20_000

	s, err := storage.Open(filepath.Join(t.TempDir(), "sort.db"))
	assert.NoError(t, err)
	tbl, err := s.CreateTable("t")
	assert.NoError(t, err)
	for i := range n {
		_, err := tbl.Insert(storage.Row{values.NewInteger(int64((i * 7919) % n)), values.NewText("x")})
		assert.NoError(t, err)
	}

	node := sortNode(&plan.SeqScan{Table: "t", Columns: []string{"a", "name"}},
		plan.SortKey{Expr: col("a")})
	op, _, err := Build(node, s)
	assert.NoError(t, err)

	assert.NoError(t, op.Open())
	prev := int64(-1)
	seen := 0
	for {
		row, err := op.Next()
		if err != nil {
			break
		}
		if row[0].Int < prev {
			t.Fatalf("row %d is out of order: %d after %d", seen, row[0].Int, prev)
		}
		prev = row[0].Int
		seen++
	}
	assert.NoError(t, op.Close())
	assert.Equal(t, n, seen)
}
