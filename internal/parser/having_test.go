package parser_test

import (
	"fmt"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/lexer"
	"github.com/vatsalpatel/sqlette/internal/parser"
	"github.com/vatsalpatel/sqlette/internal/token"
)

func TestParseGroupBy(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []ast.Expression
	}{
		{"one key", "SELECT a FROM t GROUP BY a", []ast.Expression{col("a")}},
		{"two keys", "SELECT a FROM t GROUP BY a, b", []ast.Expression{col("a"), col("b")}},
		{"expression", "SELECT a FROM t GROUP BY a + 1", []ast.Expression{
			bin(token.PLUS, col("a"), intLit("1")),
		}},
		{"qualified", "SELECT a FROM t GROUP BY t.a", []ast.Expression{
			&ast.ColumnRef{Table: "t", Name: "a"},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.DeepEqual(t, c.want, selectOf(t, c.src).GroupBy)
		})
	}
}

func TestParseHaving(t *testing.T) {
	sel := selectOf(t, "SELECT a, count(*) FROM t GROUP BY a HAVING count(*) > 1")

	assert.DeepEqual(t, []ast.Expression{col("a")}, sel.GroupBy)
	assert.DeepEqual(t, bin(token.GT, &ast.FuncCall{Name: "count", Star: true}, intLit("1")), sel.Having)
}

// HAVING without GROUP BY is legal syntax: the whole input is one group.
func TestParseHavingWithoutGroupBy(t *testing.T) {
	sel := selectOf(t, "SELECT count(*) FROM t HAVING count(*) > 1")

	assert.Equal(t, 0, len(sel.GroupBy))
	assert.DeepEqual(t, bin(token.GT, &ast.FuncCall{Name: "count", Star: true}, intLit("1")), sel.Having)
}

// Every clause in one statement, in the order the grammar accepts them.
func TestParseFullClauseStack(t *testing.T) {
	sel := selectOf(t, `SELECT a, count(*) FROM t
		WHERE a > 0
		GROUP BY a
		HAVING count(*) > 1
		ORDER BY count(*) DESC
		LIMIT 3 OFFSET 1`)

	assert.DeepEqual(t, bin(token.GT, col("a"), intLit("0")), sel.Where)
	assert.DeepEqual(t, []ast.Expression{col("a")}, sel.GroupBy)
	assert.DeepEqual(t, bin(token.GT, &ast.FuncCall{Name: "count", Star: true}, intLit("1")), sel.Having)
	assert.Equal(t, 1, len(sel.OrderBy))
	assert.True(t, sel.OrderBy[0].Desc)
	assert.DeepEqual(t, intLit("3"), sel.Limit)
	assert.DeepEqual(t, intLit("1"), sel.Offset)
}

func TestGroupByAndHavingErrors(t *testing.T) {
	for _, src := range []string{
		"SELECT a FROM t GROUP a",
		"SELECT a FROM t GROUP BY",
		"SELECT a FROM t GROUP BY a,",
		"SELECT a FROM t HAVING",
		"SELECT a FROM t HAVING GROUP BY a",
		"SELECT a FROM t ORDER BY a GROUP BY a",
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

func TestGroupByAndHavingString(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{
			"SELECT a, count(*) FROM t GROUP BY a",
			"(select (cols a count(*)) (from t) (group a))",
		},
		{
			"SELECT a FROM t GROUP BY a, b",
			"(select (cols a) (from t) (group a b))",
		},
		{
			"SELECT a, count(*) FROM t GROUP BY a HAVING count(*) > 1",
			"(select (cols a count(*)) (from t) (group a) (having (> count(*) 1)))",
		},
		{
			"SELECT count(*) FROM t WHERE a > 0 HAVING count(*) > 1",
			"(select (cols count(*)) (from t) (where (> a 0)) (having (> count(*) 1)))",
		},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			assert.Equal(t, c.want, fmt.Sprintf("%v", selectOf(t, c.src)))
		})
	}
}
