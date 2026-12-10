package storage

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// Found by the engine's query fuzz: NULL keys sort to the front of the index,
// so a scan with an upper bound reads them first and Compare(NULL, x) == -1
// passes a check that only rejects values above the bound. No comparison
// against NULL is ever true, so a bounded scan has to skip them.
func newNullKeyTable(t *testing.T) (*Store, *Table, *Index) {
	t.Helper()
	s, tbl := newTestTable(t)
	ix := addIndex(t, s, tbl, []int{0}, false)
	for _, v := range []values.Value{
		values.NewInteger(10),
		values.NewNull(),
		values.NewInteger(20),
		values.NewNull(),
		values.NewInteger(30),
	} {
		_, err := tbl.Insert(Row{v, values.NewText("row")})
		assert.NoError(t, err)
	}
	return s, tbl, ix
}

func scanKeys(t *testing.T, tbl *Table, ix *Index, low, high *Bound) []values.Value {
	t.Helper()
	c := tbl.IndexScan(ix, low, high)
	defer c.Close()

	var out []values.Value
	for c.Next() {
		out = append(out, c.Row()[0])
	}
	assert.NoError(t, c.Err())
	return out
}

func TestBoundedIndexScanSkipsNullKeys(t *testing.T) {
	_, tbl, ix := newNullKeyTable(t)

	cases := []struct {
		name      string
		low, high *Bound
		want      []values.Value
	}{
		{"upper bound only", nil, &Bound{Value: values.NewInteger(20), Inclusive: true},
			[]values.Value{values.NewInteger(10), values.NewInteger(20)}},
		{"upper bound below everything", nil, &Bound{Value: values.NewInteger(0), Inclusive: true},
			nil},
		{"exclusive upper", nil, &Bound{Value: values.NewInteger(20)},
			[]values.Value{values.NewInteger(10)}},
		{"lower bound only", &Bound{Value: values.NewInteger(20), Inclusive: true}, nil,
			[]values.Value{values.NewInteger(20), values.NewInteger(30)}},
		{"two sided", &Bound{Value: values.NewInteger(10), Inclusive: true},
			&Bound{Value: values.NewInteger(20), Inclusive: true},
			[]values.Value{values.NewInteger(10), values.NewInteger(20)}},
		{"equality", &Bound{Value: values.NewInteger(20), Inclusive: true},
			&Bound{Value: values.NewInteger(20), Inclusive: true},
			[]values.Value{values.NewInteger(20)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.DeepEqual(t, c.want, scanKeys(t, tbl, ix, c.low, c.high))
		})
	}
}

// An unbounded scan is the index itself, so it still returns everything,
// NULLs included and sorted first.
func TestUnboundedIndexScanKeepsNullKeys(t *testing.T) {
	_, tbl, ix := newNullKeyTable(t)

	assert.DeepEqual(t, []values.Value{
		values.NewNull(), values.NewNull(),
		values.NewInteger(10), values.NewInteger(20), values.NewInteger(30),
	}, scanKeys(t, tbl, ix, nil, nil))
}
