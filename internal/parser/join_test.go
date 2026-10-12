package parser_test

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/lexer"
	"github.com/vatsalpatel/sqlette/internal/parser"
	"github.com/vatsalpatel/sqlette/internal/token"
)

func tbl(name, alias string) *ast.TableRef {
	return &ast.TableRef{Name: name, Alias: alias}
}

func onEq(left, right string) ast.Expression {
	return bin(token.EQ, &ast.ColumnRef{Table: "a", Name: left}, &ast.ColumnRef{Table: "b", Name: right})
}

func TestParseJoinForms(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want ast.FromItem
	}{
		{"inner with on", "SELECT * FROM a JOIN b ON a.x = b.y", &ast.Join{
			Left: tbl("a", ""), Right: tbl("b", ""), Type: ast.InnerJoin, On: onEq("x", "y"),
		}},
		{"explicit inner", "SELECT * FROM a INNER JOIN b ON a.x = b.y", &ast.Join{
			Left: tbl("a", ""), Right: tbl("b", ""), Type: ast.InnerJoin, On: onEq("x", "y"),
		}},
		{"cross", "SELECT * FROM a CROSS JOIN b", &ast.Join{
			Left: tbl("a", ""), Right: tbl("b", ""), Type: ast.CrossJoin,
		}},
		{"comma", "SELECT * FROM a, b", &ast.Join{
			Left: tbl("a", ""), Right: tbl("b", ""), Type: ast.CrossJoin,
		}},
		{"left", "SELECT * FROM a LEFT JOIN b ON a.x = b.y", &ast.Join{
			Left: tbl("a", ""), Right: tbl("b", ""), Type: ast.LeftJoin, On: onEq("x", "y"),
		}},
		{"left outer", "SELECT * FROM a LEFT OUTER JOIN b ON a.x = b.y", &ast.Join{
			Left: tbl("a", ""), Right: tbl("b", ""), Type: ast.LeftJoin, On: onEq("x", "y"),
		}},
		{"aliases on both sides", "SELECT * FROM a AS x JOIN b AS y ON a.x = b.y", &ast.Join{
			Left: tbl("a", "x"), Right: tbl("b", "y"), Type: ast.InnerJoin, On: onEq("x", "y"),
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.DeepEqual(t, c.want, selectOf(t, c.src).From)
		})
	}
}

// A bare JOIN with no ON matches every pair, which is a cross join. SQLite reads
// it the same way, and it keeps the operator from having to special-case a nil
// condition on an inner join.
func TestBareJoinWithoutOnIsACrossJoin(t *testing.T) {
	from := selectOf(t, "SELECT * FROM a JOIN b").From

	assert.DeepEqual(t, &ast.Join{Left: tbl("a", ""), Right: tbl("b", ""), Type: ast.CrossJoin}, from)
}

// Chains are left-deep and each ON binds to its own join, so the third table
// joins the result of the first two rather than the second table alone.
func TestJoinChainsAreLeftDeep(t *testing.T) {
	from := selectOf(t, "SELECT * FROM a JOIN b ON a.x = b.y JOIN c ON b.y = c.z").From

	outer, ok := from.(*ast.Join)
	assert.True(t, ok)
	assert.DeepEqual(t, tbl("c", ""), outer.Right)
	assert.DeepEqual(t, bin(token.EQ,
		&ast.ColumnRef{Table: "b", Name: "y"},
		&ast.ColumnRef{Table: "c", Name: "z"},
	), outer.On)

	inner, ok := outer.Left.(*ast.Join)
	assert.True(t, ok)
	assert.DeepEqual(t, tbl("a", ""), inner.Left)
	assert.DeepEqual(t, tbl("b", ""), inner.Right)
	assert.DeepEqual(t, onEq("x", "y"), inner.On)
}

func TestJoinMixedWithOtherClauses(t *testing.T) {
	sel := selectOf(t, "SELECT a.x FROM a JOIN b ON a.x = b.y WHERE b.y > 1 ORDER BY a.x LIMIT 2")

	_, ok := sel.From.(*ast.Join)
	assert.True(t, ok)
	assert.DeepEqual(t, bin(token.GT, &ast.ColumnRef{Table: "b", Name: "y"}, intLit("1")), sel.Where)
	assert.Equal(t, 1, len(sel.OrderBy))
	assert.DeepEqual(t, intLit("2"), sel.Limit)
}

// RIGHT and FULL are reserved so the failure is a sentence about a missing
// feature rather than a complaint about an unexpected identifier.
func TestRightAndFullJoinAreRejectedClearly(t *testing.T) {
	for _, src := range []string{
		"SELECT * FROM a RIGHT JOIN b ON a.x = b.y",
		"SELECT * FROM a RIGHT OUTER JOIN b ON a.x = b.y",
		"SELECT * FROM a FULL JOIN b ON a.x = b.y",
		"SELECT * FROM a FULL OUTER JOIN b ON a.x = b.y",
	} {
		t.Run(src, func(t *testing.T) {
			toks, err := lexer.Lex(src)
			assert.NoError(t, err)
			_, err = parser.Parse(toks)
			assert.ErrorContains(t, err, "not supported")
		})
	}
}

func TestJoinParseErrors(t *testing.T) {
	for _, src := range []string{
		"SELECT * FROM a INNER b ON a.x = b.y",
		"SELECT * FROM a CROSS b",
		"SELECT * FROM a LEFT OUTER b ON a.x = b.y",
		"SELECT * FROM a JOIN",
		"SELECT * FROM a JOIN b ON",
		"SELECT * FROM a,",
	} {
		t.Run(src, func(t *testing.T) {
			toks, err := lexer.Lex(src)
			assert.NoError(t, err)
			if _, err := parser.Parse(toks); err == nil {
				t.Fatalf("%q should not parse", src)
			}
		})
	}
}

func TestJoinString(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{
			"SELECT * FROM a JOIN b ON a.x = b.y",
			"(select (cols *) (from (inner a b (on (= a.x b.y)))))",
		},
		{
			"SELECT * FROM a, b",
			"(select (cols *) (from (cross a b)))",
		},
		{
			"SELECT * FROM a AS x LEFT JOIN b AS y ON x.k = y.k",
			"(select (cols *) (from (left (as a x) (as b y) (on (= x.k y.k)))))",
		},
		{
			"SELECT * FROM a JOIN b ON a.x = b.y JOIN c ON b.y = c.z",
			"(select (cols *) (from (inner (inner a b (on (= a.x b.y))) c (on (= b.y c.z)))))",
		},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			assert.Equal(t, c.want, selectOf(t, c.src).String())
		})
	}
}
