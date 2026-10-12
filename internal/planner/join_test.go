package planner_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/vatsalpatel/sqlette/internal/assert"
	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/catalog"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/planner"
)

func joinCat(t *testing.T, indexes ...*catalog.Index) *catalog.Catalog {
	t.Helper()
	c := cat(t)
	assert.NoError(t, c.Create(&catalog.Table{Name: "u", Columns: []catalog.Column{
		{Name: "a", Type: "INT"},
		{Name: "d", Type: "TEXT"},
	}}))
	for _, ix := range indexes {
		assert.NoError(t, c.CreateIndex(ix))
	}
	return c
}

func joinPlan(t *testing.T, sql string) plan.Node {
	t.Helper()
	node, err := planner.Select(joinCat(t), stmt(t, sql))
	assert.NoError(t, err)
	return under(t, node)
}

func joinErr(t *testing.T, sql string) error {
	t.Helper()
	_, err := planner.Select(joinCat(t), stmt(t, sql))
	return err
}

// shape renders the tree the way EXPLAIN would, so a placement test reads as the
// plan it is asserting instead of a stack of type assertions.
func shape(node plan.Node, depth int) string {
	pad := strings.Repeat("  ", depth)
	switch n := node.(type) {
	case *plan.SeqScan:
		return fmt.Sprintf("%s(seqscan %s)", pad, n.Table)
	case *plan.IndexScan:
		return fmt.Sprintf("%s(indexscan %s using %s)", pad, n.Table, n.Index)
	case *plan.Filter:
		return fmt.Sprintf("%s(filter %v)\n", pad, n.Predicate) + shape(n.Input, depth+1)
	case *plan.Join:
		head := fmt.Sprintf("%s(%v-join", pad, n.Type)
		if n.On != nil {
			head += fmt.Sprintf(" (on %v)", n.On)
		}
		return head + ")\n" + shape(n.Left, depth+1) + "\n" + shape(n.Right, depth+1)
	default:
		return fmt.Sprintf("%s(%T)", pad, node)
	}
}

func assertShape(t *testing.T, want string, node plan.Node) {
	t.Helper()
	got := shape(node, 0)
	if got != want {
		t.Fatalf("plan is\n%s\nwant\n%s", got, want)
	}
}

// Each conjunct lands at the lowest node that can evaluate it. The single-table
// one goes inside the scan it names, where the index chooser gets a look at it;
// the join condition stays on the join.
func TestPredicatesSinkToTheLowestNode(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(filter (= t.a u.a))",
		"  (inner-join)",
		"    (filter (= t.b 'x'))",
		"      (seqscan t)",
		"    (seqscan u)",
	}, "\n"), joinPlan(t, "SELECT * FROM t JOIN u ON t.a = u.a WHERE t.b = 'x'"))
}

// In a chain, a join condition belongs to the join that first covers both of its
// tables rather than to the top of the tree.
func TestThreeWayJoinPlacesEachConditionAtItsOwnJoin(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(filter (= u.a t2.a))",
		"  (inner-join)",
		"    (filter (= t.a u.a))",
		"      (inner-join)",
		"        (seqscan t)",
		"        (seqscan u)",
		"    (seqscan t)",
	}, "\n"), joinPlan(t, "SELECT * FROM t JOIN u ON t.a = u.a JOIN t AS t2 ON u.a = t2.a"))
}

// A bare column name is resolved against the catalog: b exists only in t, so the
// predicate can still be pushed even though the query never says which table.
func TestUnqualifiedColumnIsResolvedAndPushed(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(filter (= t.a u.a))",
		"  (inner-join)",
		"    (filter (= b 'x'))",
		"      (seqscan t)",
		"    (seqscan u)",
	}, "\n"), joinPlan(t, "SELECT * FROM t JOIN u ON t.a = u.a WHERE b = 'x'"))
}

// Both tables have a column a, so nothing can be concluded about where the
// predicate belongs. It stays at the top and Build reports the ambiguity.
func TestAmbiguousColumnStaysAtTheTop(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(filter (= a 1))",
		"  (filter (= t.a u.a))",
		"    (inner-join)",
		"      (seqscan t)",
		"      (seqscan u)",
	}, "\n"), joinPlan(t, "SELECT * FROM t JOIN u ON t.a = u.a WHERE a = 1"))
}

// A predicate naming no column at all can be evaluated anywhere, so it sinks
// rather than running once per row of the product.
func TestConstantPredicateDoesNotSitAboveTheJoin(t *testing.T) {
	assertShape(t, strings.Join([]string{
		"(cross-join)",
		"  (filter (= 1 1))",
		"    (seqscan t)",
		"  (seqscan u)",
	}, "\n"), joinPlan(t, "SELECT * FROM t, u WHERE 1 = 1"))
}

// The payoff: a predicate that reaches a scan is a predicate the M6 chooser can
// turn into an index bound, inside a join.
func TestPushedPredicateBecomesAnIndexScan(t *testing.T) {
	c := joinCat(t, &catalog.Index{Name: "idx_u_a", Table: "u", Columns: []string{"a"}})
	node, err := planner.Select(c, stmt(t, "SELECT * FROM t JOIN u ON t.a = u.a WHERE u.a = 5"))
	assert.NoError(t, err)

	assertShape(t, strings.Join([]string{
		"(filter (= t.a u.a))",
		"  (inner-join)",
		"    (seqscan t)",
		"    (indexscan u using idx_u_a)",
	}, "\n"), under(t, node))
}

// The invariant the whole stage rests on: moving predicates around must never
// lose one or apply one twice.
func TestEveryConjunctSurvivesPlacement(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{"SELECT * FROM t JOIN u ON t.a = u.a WHERE t.b = 'x'",
			[]string{"(= t.a u.a)", "(= t.b 'x')"}},
		{"SELECT * FROM t JOIN u ON t.a = u.a WHERE t.b = 'x' AND u.d = 'y' AND t.c > 1",
			[]string{"(= t.a u.a)", "(= t.b 'x')", "(= u.d 'y')", "(> t.c 1)"}},
		{"SELECT * FROM t JOIN u ON t.a = u.a JOIN t AS t2 ON u.a = t2.a WHERE t2.b = 'z'",
			[]string{"(= t.a u.a)", "(= u.a t2.a)", "(= t2.b 'z')"}},
		{"SELECT * FROM t, u WHERE t.a = u.a AND a = 1",
			[]string{"(= t.a u.a)", "(= a 1)"}},
	}
	for _, c := range cases {
		t.Run(c.sql, func(t *testing.T) {
			got := predicatesIn(joinPlan(t, c.sql))
			assertSameSet(t, c.want, got)
		})
	}
}

func predicatesIn(node plan.Node) []string {
	switch n := node.(type) {
	case *plan.Filter:
		var out []string
		for _, p := range splitAnd(n.Predicate) {
			out = append(out, fmt.Sprintf("%v", p))
		}
		return append(out, predicatesIn(n.Input)...)
	case *plan.Join:
		return append(predicatesIn(n.Left), predicatesIn(n.Right)...)
	default:
		return nil
	}
}

func splitAnd(e ast.Expression) []ast.Expression {
	b, ok := e.(*ast.Binary)
	if !ok || b.Op.String() != "AND" {
		return []ast.Expression{e}
	}
	return append(splitAnd(b.Left), splitAnd(b.Right)...)
}

func assertSameSet(t *testing.T, want, got []string) {
	t.Helper()
	counts := map[string]int{}
	for _, w := range want {
		counts[w]++
	}
	for _, g := range got {
		counts[g]--
	}
	for k, n := range counts {
		if n > 0 {
			t.Fatalf("%q was dropped from the plan (have %v)", k, got)
		}
		if n < 0 {
			t.Fatalf("%q appears %d extra times in the plan (have %v)", k, -n, got)
		}
	}
}

// Pushdown makes an unaliased self join dangerous: both sides key on the same
// name, so a predicate would filter only one copy while the joined scope would
// have called it ambiguous. Refuse it instead.
func TestUnaliasedSelfJoinIsRejected(t *testing.T) {
	assert.ErrorContains(t, joinErr(t, "SELECT * FROM t JOIN t ON t.a = t.a"), "alias")
}

func TestCommaJoinIsACrossJoin(t *testing.T) {
	filter, ok := joinPlan(t, "SELECT * FROM t, u WHERE t.a = u.a").(*plan.Filter)
	assert.True(t, ok)
	assert.Equal(t, "(= t.a u.a)", fmt.Sprintf("%v", filter.Predicate))

	join, ok := filter.Input.(*plan.Join)
	assert.True(t, ok)
	assert.Equal(t, ast.CrossJoin, join.Type)
}

func TestCrossJoinWithNoPredicateHasNoFilter(t *testing.T) {
	_, ok := joinPlan(t, "SELECT * FROM t, u").(*plan.Join)
	assert.True(t, ok)
}

func TestJoinAliasesReachTheScans(t *testing.T) {
	join := joinPlan(t, "SELECT * FROM t AS x JOIN u AS y ON x.a = y.a").(*plan.Filter).Input.(*plan.Join)
	assert.Equal(t, "x", join.Left.(*plan.SeqScan).Alias)
	assert.Equal(t, "y", join.Right.(*plan.SeqScan).Alias)
}

func TestUnknownTableOnEitherSide(t *testing.T) {
	assert.ErrorContains(t, joinErr(t, "SELECT * FROM nosuch JOIN u ON u.a = 1"), "nosuch")
	assert.ErrorContains(t, joinErr(t, "SELECT * FROM t JOIN nosuch ON t.a = 1"), "nosuch")
}

func TestJoinUnderTheRestOfThePipeline(t *testing.T) {
	node, err := planner.Select(joinCat(t), stmt(t, "SELECT t.b FROM t JOIN u ON t.a = u.a ORDER BY u.d LIMIT 2"))
	assert.NoError(t, err)

	limit, ok := node.(*plan.Limit)
	assert.True(t, ok)
	sort, ok := limit.Input.(*plan.Project).Input.(*plan.Sort)
	assert.True(t, ok)
	_, ok = sort.Input.(*plan.Filter).Input.(*plan.Join)
	assert.True(t, ok)
}
