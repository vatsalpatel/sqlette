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

func call(name string, args ...ast.Expression) *ast.FuncCall {
	return &ast.FuncCall{Name: name, Args: args}
}

func TestParseFunctionCalls(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want ast.Expression
	}{
		{"count star", "count(*)", &ast.FuncCall{Name: "count", Star: true}},
		{"one column", "max(a)", call("max", col("a"))},
		{"qualified column", "max(t.a)", call("max", &ast.ColumnRef{Table: "t", Name: "a"})},
		{"expression argument", "sum(a + 1)", call("sum", bin(token.PLUS, col("a"), intLit("1")))},
		{"two arguments", "foo(a, 1)", call("foo", col("a"), intLit("1"))},
		{"no arguments", "now()", call("now")},
		{"nested call", "max(abs(a))", call("max", call("abs", col("a")))},
		{"literal argument", "length('x')", call("length", lit(token.STRING, "x"))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.DeepEqual(t, c.want, mustParseExpr(t, c.src))
		})
	}
}

// Names are folded at parse time so the aggregate switch can compare against a
// lowercase literal and so COUNT(*) and count(*) name the same output column.
func TestFunctionNamesAreLowercased(t *testing.T) {
	assert.DeepEqual(t, &ast.FuncCall{Name: "count", Star: true}, mustParseExpr(t, "COUNT(*)"))
	assert.DeepEqual(t, call("sum", col("a")), mustParseExpr(t, "SuM(a)"))
}

// A call is a prefix construct, so the Pratt loop needs no binding power for the
// open paren and the operators around a call bind exactly as they would around
// any other operand.
func TestCallsInsideExpressions(t *testing.T) {
	assert.DeepEqual(t,
		bin(token.PLUS, &ast.FuncCall{Name: "count", Star: true}, intLit("1")),
		mustParseExpr(t, "count(*) + 1"))

	assert.DeepEqual(t,
		bin(token.SLASH, call("sum", col("a")), &ast.FuncCall{Name: "count", Star: true}),
		mustParseExpr(t, "sum(a) / count(*)"))

	assert.DeepEqual(t,
		bin(token.GT, call("sum", col("a")), intLit("10")),
		mustParseExpr(t, "sum(a) > 10"))
}

func TestCallInEveryClause(t *testing.T) {
	sel := selectOf(t, "SELECT count(*) FROM t WHERE sum(a) > 1 ORDER BY max(b) LIMIT 2")

	assert.DeepEqual(t, &ast.FuncCall{Name: "count", Star: true}, sel.Columns[0].Expr)
	assert.DeepEqual(t, bin(token.GT, call("sum", col("a")), intLit("1")), sel.Where)
	assert.DeepEqual(t, call("max", col("b")), sel.OrderBy[0].Expr)
}

func TestFunctionString(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{"count(*)", "count(*)"},
		{"max(a)", "max(a)"},
		{"foo(a, 1)", "foo(a, 1)"},
		{"now()", "now()"},
		{"sum(a + 1)", "sum((+ a 1))"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			assert.Equal(t, c.want, fmt.Sprintf("%v", mustParseExpr(t, c.src)))
		})
	}
}

func TestFunctionParseErrors(t *testing.T) {
	for _, src := range []string{
		"SELECT count(",
		"SELECT count(*",
		"SELECT count(a,",
		"SELECT count(*, a)",
		"SELECT count(a b)",
		"SELECT t.foo(a) FROM t",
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
