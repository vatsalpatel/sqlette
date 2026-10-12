package exec

import (
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/storage"
	"github.com/vatsalpatel/sqlette/internal/token"
	"github.com/vatsalpatel/sqlette/internal/values"
)

func leftJoinNode(left, right plan.Node, on ast.Expression) *plan.Join {
	return &plan.Join{Left: left, Right: right, Type: ast.LeftJoin, On: on}
}

func onAEqualsB() ast.Expression {
	return bin(token.EQ,
		&ast.ColumnRef{Table: "a", Name: "id"},
		&ast.ColumnRef{Table: "b", Name: "id"},
	)
}

// a: (1,one) (2,two) (3,three)   b: (1,ten) (3,thirty)
var outerLeft = []storage.Row{
	{values.NewInteger(1), values.NewText("one")},
	{values.NewInteger(2), values.NewText("two")},
	{values.NewInteger(3), values.NewText("three")},
}

var outerRight = []storage.Row{
	{values.NewInteger(1), values.NewText("ten")},
	{values.NewInteger(3), values.NewText("thirty")},
}

func tags(rows []storage.Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		if r[3].Type == values.Null {
			out[i] = r[1].Text + "/NULL"
			continue
		}
		out[i] = r[1].Text + "/" + r[3].Text
	}
	return out
}

// Every left row appears exactly once: matched rows paired, unmatched rows
// padded with a NULL for each right column.
func TestLeftJoinKeepsUnmatchedLeftRows(t *testing.T) {
	s := newJoinStore(t, outerLeft, outerRight)

	rows := runPlan(t, leftJoinNode(scanA(), scanB(), onAEqualsB()), s)

	assert.DeepEqual(t, []string{"one/ten", "two/NULL", "three/thirty"}, tags(rows))
	assert.DeepEqual(t, storage.Row{
		values.NewInteger(2), values.NewText("two"),
		values.NewNull(), values.NewNull(),
	}, rows[1])
}

// A left row that matches several right rows is not padded, and appears once
// per match rather than once in total.
func TestLeftJoinWithSeveralMatches(t *testing.T) {
	s := newJoinStore(t, outerLeft, []storage.Row{
		{values.NewInteger(1), values.NewText("first")},
		{values.NewInteger(1), values.NewText("second")},
	})

	rows := runPlan(t, leftJoinNode(scanA(), scanB(), onAEqualsB()), s)

	assert.DeepEqual(t, []string{"one/first", "one/second", "two/NULL", "three/NULL"}, tags(rows))
}

// NULL = NULL is NULL, so a NULL key never matches and the row is padded.
func TestLeftJoinPadsNullKeys(t *testing.T) {
	s := newJoinStore(t, []storage.Row{
		{values.NewNull(), values.NewText("nokey")},
	}, []storage.Row{
		{values.NewNull(), values.NewText("alsonull")},
	})

	rows := runPlan(t, leftJoinNode(scanA(), scanB(), onAEqualsB()), s)
	assert.DeepEqual(t, []string{"nokey/NULL"}, tags(rows))
}

func TestLeftJoinWithAnEmptyRightSide(t *testing.T) {
	s := newJoinStore(t, outerLeft, nil)

	rows := runPlan(t, leftJoinNode(scanA(), scanB(), onAEqualsB()), s)
	assert.DeepEqual(t, []string{"one/NULL", "two/NULL", "three/NULL"}, tags(rows))
}

func TestLeftJoinWithAnEmptyLeftSide(t *testing.T) {
	s := newJoinStore(t, nil, outerRight)

	assert.Equal(t, 0, len(runPlan(t, leftJoinNode(scanA(), scanB(), onAEqualsB()), s)))
}

// An ON that no pair satisfies pads every left row rather than returning none.
func TestLeftJoinWithAnUnsatisfiableCondition(t *testing.T) {
	s := newJoinStore(t, outerLeft, outerRight)

	on := bin(token.EQ, &ast.ColumnRef{Table: "b", Name: "id"}, intLit("999"))
	rows := runPlan(t, leftJoinNode(scanA(), scanB(), on), s)

	assert.DeepEqual(t, []string{"one/NULL", "two/NULL", "three/NULL"}, tags(rows))
}

func TestLeftJoinRescans(t *testing.T) {
	s := newJoinStore(t, outerLeft, outerRight)

	op, _, err := Build(leftJoinNode(scanA(), scanB(), onAEqualsB()), s)
	assert.NoError(t, err)

	for range 3 {
		assert.DeepEqual(t, []string{"one/ten", "two/NULL", "three/thirty"}, tags(drain(t, op)))
	}
}

func TestJoinConditionIsValidatedAtPlanTime(t *testing.T) {
	s := newJoinStore(t, outerLeft, outerRight)

	on := bin(token.EQ, col("nosuch"), intLit("1"))
	_, _, err := Build(leftJoinNode(scanA(), scanB(), on), s)
	assert.ErrorContains(t, err, "nosuch")
}

// An inner join carries no condition, so the operator must not start filtering
// pairs when the planner leaves On nil.
func TestInnerJoinIgnoresTheConditionPath(t *testing.T) {
	s := newJoinStore(t, outerLeft, outerRight)

	rows := runPlan(t, joinNode(scanA(), scanB()), s)
	assert.Equal(t, 6, len(rows))
}
