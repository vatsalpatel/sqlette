package exec

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/storage"
	"github.com/vatsalpatel/sqlette/internal/token"
	"github.com/vatsalpatel/sqlette/internal/values"
)

// Found by the differential harness. x IS NULL has to compare its right
// operand, not test its left one for truth: as a truth test, every value that
// is not a non-zero integer reports itself as NULL, so 0, ” and any text or
// real all answer IS NULL with true.
func TestIsNullComparesBothOperands(t *testing.T) {
	nullLit := &ast.Literal{Kind: token.NULL, Value: "NULL"}
	isNull := func(e ast.Expression) ast.Expression {
		return &ast.Binary{Left: e, Op: token.IS, Right: nullLit}
	}

	scope := Scope{{Table: "t", Name: "a"}}
	cases := []struct {
		name string
		v    values.Value
		want values.Value
	}{
		{"null is null", values.NewNull(), values.NewInteger(1)},
		{"zero is not null", values.NewInteger(0), values.NewInteger(0)},
		{"one is not null", values.NewInteger(1), values.NewInteger(0)},
		{"text is not null", values.NewText("x"), values.NewInteger(0)},
		{"empty text is not null", values.NewText(""), values.NewInteger(0)},
		{"real is not null", values.NewReal(1.5), values.NewInteger(0)},
		{"zero real is not null", values.NewReal(0), values.NewInteger(0)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Eval(isNull(col("a")), storageRow(c.v), scope)
			assert.NoError(t, err)
			assert.DeepEqual(t, c.want, got)
		})
	}
}

// IS NOT NULL is parsed as NOT (x IS NULL), so it inherits whatever IS does.
func TestIsNotNull(t *testing.T) {
	nullLit := &ast.Literal{Kind: token.NULL, Value: "NULL"}
	scope := Scope{{Table: "t", Name: "a"}}
	expr := &ast.Unary{Op: token.NOT, Operand: &ast.Binary{
		Left: col("a"), Op: token.IS, Right: nullLit,
	}}

	got, err := Eval(expr, storageRow(values.NewText("x")), scope)
	assert.NoError(t, err)
	assert.DeepEqual(t, values.NewInteger(1), got)

	got, err = Eval(expr, storageRow(values.NewNull()), scope)
	assert.NoError(t, err)
	assert.DeepEqual(t, values.NewInteger(0), got)
}

// IS against a non-NULL right operand is an equality that treats NULL as a
// value rather than as unknown.
func TestIsAgainstAValue(t *testing.T) {
	scope := Scope{{Table: "t", Name: "a"}}
	expr := &ast.Binary{Left: col("a"), Op: token.IS, Right: intLit("5")}

	got, err := Eval(expr, storageRow(values.NewInteger(5)), scope)
	assert.NoError(t, err)
	assert.DeepEqual(t, values.NewInteger(1), got)

	got, err = Eval(expr, storageRow(values.NewInteger(6)), scope)
	assert.NoError(t, err)
	assert.DeepEqual(t, values.NewInteger(0), got)

	got, err = Eval(expr, storageRow(values.NewNull()), scope)
	assert.NoError(t, err)
	assert.DeepEqual(t, values.NewInteger(0), got)
}

// The parser has produced Unary{MINUS} since M1 and Eval never handled it, so
// -a, WHERE a = -2 and ORDER BY -a all failed.
func TestEvalUnaryMinus(t *testing.T) {
	scope := Scope{{Table: "t", Name: "a"}}
	expr := &ast.Unary{Op: token.MINUS, Operand: col("a")}

	cases := []struct {
		in, want values.Value
	}{
		{values.NewInteger(7), values.NewInteger(-7)},
		{values.NewInteger(-7), values.NewInteger(7)},
		{values.NewInteger(0), values.NewInteger(0)},
		{values.NewReal(2.5), values.NewReal(-2.5)},
		{values.NewNull(), values.NewNull()},
	}
	for _, c := range cases {
		got, err := Eval(expr, storageRow(c.in), scope)
		assert.NoError(t, err)
		assert.DeepEqual(t, c.want, got)
	}
}

// EvalConst backs INSERT, so without this a negative number cannot be stored.
func TestEvalConstUnaryMinus(t *testing.T) {
	got, err := EvalConst(&ast.Unary{Op: token.MINUS, Operand: intLit("2")})
	assert.NoError(t, err)
	assert.DeepEqual(t, values.NewInteger(-2), got)

	got, err = EvalConst(&ast.Unary{
		Op:      token.MINUS,
		Operand: &ast.Literal{Kind: token.FLOAT, Value: "2.5"},
	})
	assert.NoError(t, err)
	assert.DeepEqual(t, values.NewReal(-2.5), got)
}

func storageRow(v values.Value) storage.Row { return storage.Row{v} }
