package planner

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/catalog"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/token"
)

func ScanTable(cat *catalog.Catalog, tbl *catalog.Table, alias string, where ast.Expression) plan.Node {
	ix := cat.IndexesFor(tbl.Name)
	slices.SortFunc(ix, func(a, b *catalog.Index) int { return strings.Compare(a.Name, b.Name) })
	return Scan(tbl, alias, ix, where)
}

func Scan(tbl *catalog.Table, alias string, indexes []*catalog.Index, where ast.Expression) plan.Node {
	cols := make([]string, len(tbl.Columns))
	for i, c := range tbl.Columns {
		cols[i] = c.Name
	}
	seq := func() plan.Node { return filtered(&plan.SeqScan{Table: tbl.Name, Alias: alias, Columns: cols}, where) }
	if where == nil || len(indexes) == 0 {
		return seq()
	}

	parts := conjuncts(where)
	var usable []predicate
	for _, p := range parts {
		if p, ok := match(p); ok {
			usable = append(usable, p)
		}
	}
	if len(usable) == 0 {
		return seq()
	}

	var best *catalog.Index
	var bestPreds []predicate
	bestScore := 0
	for _, ix := range indexes {
		if len(ix.Columns) == 0 {
			continue
		}
		var preds []predicate
		for _, p := range usable {
			if strings.EqualFold(p.column, ix.Columns[0]) {
				preds = append(preds, p)
			}
		}
		if s := score(preds); s > bestScore {
			best, bestPreds, bestScore = ix, preds, s
		}
	}
	if best == nil {
		return seq()
	}

	low, high, used := bounds(bestPreds)
	scan := &plan.IndexScan{
		Table:   tbl.Name,
		Alias:   alias,
		Columns: cols,
		Index:   best.Name,
		Column:  best.Columns[0],
		Low:     low,
		High:    high,
	}
	return filtered(scan, residual(parts, used))
}

func Select(cat *catalog.Catalog, stmt *ast.SelectStmt) (plan.Node, error) {
	var node plan.Node
	switch from := stmt.From.(type) {
	case nil:
		node = &plan.OneRow{}
		if stmt.Where != nil {
			node = &plan.Filter{Input: node, Predicate: stmt.Where}
		}
	case *ast.TableRef:
		tbl, ok := cat.Get(from.Name)
		if !ok {
			return nil, fmt.Errorf("table %s does not exist", from.Name)
		}
		node = ScanTable(cat, tbl, from.Alias, stmt.Where)
	case *ast.Join:
		srcs := map[string]*catalog.Table{}
		if err := collectSources(cat, from, srcs); err != nil {
			return nil, err
		}
		var pool []ast.Expression
		collectOn(from, &pool)
		if stmt.Where != nil {
			pool = append(pool, conjuncts(stmt.Where)...)
		}
		placed := make([]bool, len(pool))
		joined, _, err := buildFrom(cat, from, srcs, pool, placed)
		if err != nil {
			return nil, err
		}
		var rest []ast.Expression
		for i, p := range pool {
			if !placed[i] {
				rest = append(rest, p)
			}
		}
		node = filtered(joined, conjoin(rest))
	default:
		return nil, fmt.Errorf("unknown from clause %T", stmt.From)
	}

	ap, err := planAggregates(stmt)
	if err != nil {
		return nil, err
	}
	if ap.grouped {
		node = &plan.Aggregate{Input: node, GroupBy: ap.groups, Aggs: ap.calls}
		node = filtered(node, ap.having)
	}
	if len(ap.keys) > 0 {
		node = &plan.Sort{Input: node, Keys: ap.keys}
	}
	node = &plan.Project{Input: node, Columns: ap.cols}

	if stmt.Limit != nil {
		count, offset, err := limitFor(stmt)
		if err != nil {
			return nil, err
		}
		node = &plan.Limit{Input: node, Count: count, Offset: offset}
	}
	return node, nil
}

type predicate struct {
	src    ast.Expression
	column string
	op     token.Kind
	value  ast.Expression
}

func conjuncts(e ast.Expression) []ast.Expression {
	b, ok := e.(*ast.Binary)
	if !ok || b.Op != token.AND {
		return []ast.Expression{e}
	}
	return append(conjuncts(b.Left), conjuncts(b.Right)...)
}

func match(e ast.Expression) (predicate, bool) {
	b, ok := e.(*ast.Binary)
	if !ok {
		return predicate{}, false
	}
	switch b.Op {
	case token.EQ, token.LT, token.LTE, token.GT, token.GTE:
	default:
		return predicate{}, false
	}

	if c, ok := b.Left.(*ast.ColumnRef); ok {
		if lit, ok := b.Right.(*ast.Literal); ok && usableLiteral(lit) {
			return predicate{src: e, column: c.Name, op: b.Op, value: lit}, ok
		}
	}

	if c, ok := b.Right.(*ast.ColumnRef); ok {
		if lit, ok := b.Left.(*ast.Literal); ok && usableLiteral(lit) {
			return predicate{src: e, column: c.Name, op: mirror(b.Op), value: lit}, ok
		}
	}
	return predicate{}, false
}

func usableLiteral(l *ast.Literal) bool { return l.Kind != token.NULL }

func mirror(op token.Kind) token.Kind {
	switch op {
	case token.LT:
		return token.GT
	case token.GT:
		return token.LT
	case token.LTE:
		return token.GTE
	case token.GTE:
		return token.LTE
	default:
		return op
	}
}

func score(preds []predicate) int {
	var eq, low, high bool
	for _, p := range preds {
		switch p.op {
		case token.EQ:
			eq = true
		case token.LT, token.LTE:
			high = true
		case token.GT, token.GTE:
			low = true
		}
	}
	switch {
	case eq:
		return 3
	case low && high:
		return 2
	case low || high:
		return 1
	default:
		return 0
	}
}

func bounds(preds []predicate) (low, high *plan.Bound, used map[ast.Expression]bool) {
	used = make(map[ast.Expression]bool)
	for _, p := range preds {
		if p.op == token.EQ {
			b := &plan.Bound{Value: p.value, Inclusive: true}
			used[p.src] = true
			return b, b, used
		}
	}

	for _, p := range preds {
		switch p.op {
		case token.GT, token.GTE:
			if low == nil {
				low = &plan.Bound{Value: p.value, Inclusive: p.op == token.GTE}
				used[p.src] = true
			}
		case token.LT, token.LTE:
			if high == nil {
				high = &plan.Bound{Value: p.value, Inclusive: p.op == token.LTE}
				used[p.src] = true
			}
		}
	}
	return low, high, used
}

func residual(parts []ast.Expression, used map[ast.Expression]bool) ast.Expression {
	var out ast.Expression
	for _, p := range parts {
		if used[p] {
			continue
		}
		if out == nil {
			out = p
			continue
		}
		out = &ast.Binary{Left: out, Op: token.AND, Right: p}
	}
	return out
}

func filtered(node plan.Node, where ast.Expression) plan.Node {
	if where == nil {
		return node
	}
	return &plan.Filter{Input: node, Predicate: where}
}

func sortKeysFor(stmt *ast.SelectStmt) ([]plan.SortKey, error) {
	keys := make([]plan.SortKey, 0, len(stmt.OrderBy))
	for _, term := range stmt.OrderBy {
		expr, err := orderExpr(term.Expr, stmt.Columns)
		if err != nil {
			return nil, err
		}
		keys = append(keys, plan.SortKey{Expr: expr, Desc: term.Desc})
	}
	return keys, nil
}

func orderExpr(expr ast.Expression, cols []ast.ResultColumn) (ast.Expression, error) {
	if lit, ok := expr.(*ast.Literal); ok && lit.Kind == token.INT {
		for _, col := range cols {
			if _, ok := col.Expr.(*ast.Star); ok {
				return nil, fmt.Errorf("ORDER BY cardinal is not supported with *")
			}
		}
		n, err := strconv.Atoi(lit.Value)
		if err != nil || n < 1 || n > len(cols) {
			return nil, fmt.Errorf("ORDER BY position %s is out of range", lit.Value)
		}
		return cols[n-1].Expr, nil
	}
	if ref, ok := expr.(*ast.ColumnRef); ok && ref.Table == "" {
		for _, col := range cols {
			if col.Alias != "" && strings.EqualFold(col.Alias, ref.Name) {
				return col.Expr, nil
			}
		}
	}
	return expr, nil
}

func limitFor(stmt *ast.SelectStmt) (count, offset int64, err error) {
	count, err = intLiteral(stmt.Limit)
	if err != nil {
		return 0, 0, err
	}
	if count < 0 {
		count = -1
	}
	if stmt.Offset != nil {
		offset, err = intLiteral(stmt.Offset)
		if err != nil {
			return 0, 0, err
		}
		if offset < 0 {
			offset = 0
		}
	}
	return count, offset, nil
}

func intLiteral(expr ast.Expression) (int64, error) {
	if u, ok := expr.(*ast.Unary); ok && u.Op == token.MINUS {
		n, err := intLiteral(u.Operand)
		return -n, err
	}
	lit, ok := expr.(*ast.Literal)
	if !ok || lit.Kind != token.INT {
		return 0, fmt.Errorf("expected integer literal, got %T", expr)
	}
	return strconv.ParseInt(lit.Value, 10, 64)
}

func conjoin(preds []ast.Expression) ast.Expression {
	var out ast.Expression
	for _, p := range preds {
		if out == nil {
			out = p
			continue
		}
		out = &ast.Binary{Left: out, Op: token.AND, Right: p}
	}
	return out
}

func sourceKey(ref *ast.TableRef) string {
	if ref.Alias != "" {
		return strings.ToLower(ref.Alias)
	}
	return strings.ToLower(ref.Name)
}

func collectSources(cat *catalog.Catalog, item ast.FromItem, out map[string]*catalog.Table) error {
	switch it := item.(type) {
	case *ast.TableRef:
		tbl, ok := cat.Get(it.Name)
		if !ok {
			return fmt.Errorf("table %s does not exist", it.Name)
		}
		key := sourceKey(it)
		if _, dup := out[key]; dup {
			return fmt.Errorf("%s appears twice in FROM, use an alias", key)
		}
		out[key] = tbl
		return nil
	case *ast.Join:
		if err := collectSources(cat, it.Left, out); err != nil {
			return err
		}
		return collectSources(cat, it.Right, out)
	default:
		return fmt.Errorf("unknown FROM clause %T", item)
	}
}

func collectOn(item ast.FromItem, pool *[]ast.Expression) {
	join, ok := item.(*ast.Join)
	if !ok {
		return
	}
	collectOn(join.Left, pool)
	collectOn(join.Right, pool)
	if join.Type == ast.LeftJoin {
		return
	}
	if join.On != nil {
		*pool = append(*pool, conjuncts(join.On)...)
	}
}

func sourcesOf(expr ast.Expression, srcs map[string]*catalog.Table) (map[string]bool, bool) {
	out := map[string]bool{}
	ok := true
	var walk func(ast.Expression)
	walk = func(e ast.Expression) {
		switch n := e.(type) {
		case *ast.ColumnRef:
			if n.Table != "" {
				out[strings.ToLower(n.Table)] = true
				return
			}
			found := ""
			for key, tbl := range srcs {
				if _, has := tbl.ColumnIndex(n.Name); has {
					if found != "" {
						ok = false
						return
					}
					found = key
				}
			}
			if found == "" {
				ok = false
				return
			}
			out[found] = true
		case *ast.Binary:
			walk(n.Left)
			walk(n.Right)
		case *ast.Unary:
			walk(n.Operand)
		case *ast.Star:
			ok = false
		}
	}
	walk(expr)
	return out, ok
}

func buildFrom(cat *catalog.Catalog, item ast.FromItem, srcs map[string]*catalog.Table,
	pool []ast.Expression, placed []bool) (plan.Node, map[string]bool, error) {

	switch it := item.(type) {
	case *ast.TableRef:
		tbl, ok := cat.Get(it.Name)
		if !ok {
			return nil, nil, fmt.Errorf("table %s does not exist", it.Name)
		}
		mine := map[string]bool{sourceKey(it): true}
		here := take(pool, placed, srcs, mine)
		return ScanTable(cat, tbl, it.Alias, conjoin(here)), mine, nil

	case *ast.Join:
		left, leftSrc, err := buildFrom(cat, it.Left, srcs, pool, placed)
		if err != nil {
			return nil, nil, err
		}
		var right plan.Node
		var rightSrc map[string]bool
		if it.Type == ast.LeftJoin {
			right, rightSrc, err = buildFrom(cat, it.Right, srcs, nil, nil)
		} else {
			right, rightSrc, err = buildFrom(cat, it.Right, srcs, pool, placed)
		}
		if err != nil {
			return nil, nil, err
		}
		mine := map[string]bool{}
		for k := range leftSrc {
			mine[k] = true
		}
		for k := range rightSrc {
			mine[k] = true
		}
		node := &plan.Join{Left: left, Right: right, Type: it.Type}
		if it.Type == ast.LeftJoin {
			node.On = it.On
			return node, mine, nil
		}
		return filtered(node, conjoin(take(pool, placed, srcs, mine))), mine, nil
	default:
		return nil, nil, fmt.Errorf("unknown FROM clause %T", item)
	}
}

func take(pool []ast.Expression, placed []bool, srcs map[string]*catalog.Table, mine map[string]bool) []ast.Expression {
	var out []ast.Expression
	for i, p := range pool {
		if placed[i] {
			continue
		}
		used, ok := sourcesOf(p, srcs)
		if !ok {
			continue
		}
		fits := true
		for k := range used {
			if !mine[k] {
				fits = false
				break
			}
		}
		if fits {
			placed[i] = true
			out = append(out, p)
		}
	}
	return out
}

var aggregateNames = map[string]bool{
	"count": true,
	"sum":   true,
	"avg":   true,
	"min":   true,
	"max":   true,
}

type aggExtract struct {
	groups []ast.Expression
	calls  []plan.AggCall
	found  bool
}

func (a *aggExtract) rewrite(expr ast.Expression) (ast.Expression, error) {
	if i, ok := a.groupIndex(expr); ok {
		return &ast.Slot{Index: i, Label: fmt.Sprintf("%v", expr)}, nil
	}
	switch e := expr.(type) {
	case *ast.FuncCall:
		if !aggregateNames[e.Name] {
			return nil, fmt.Errorf("unknown function %s", e.Name)
		}
		if e.Star && e.Name != "count" {
			return nil, fmt.Errorf("%s(*) is not supported", e.Name)
		}
		if !e.Star && len(e.Args) != 1 {
			return nil, fmt.Errorf("%s() takes exactly one argument", e.Name)
		}
		a.found = true
		label := fmt.Sprintf("%v", e)
		for i, c := range a.calls {
			if c.Label == label {
				return &ast.Slot{Index: len(a.groups) + i, Label: label}, nil
			}
		}
		call := plan.AggCall{Name: e.Name, Star: e.Star, Label: label}
		if !e.Star {
			call.Arg = e.Args[0]
		}
		a.calls = append(a.calls, call)
		return &ast.Slot{Index: len(a.groups) + len(a.calls) - 1, Label: label}, nil
	case *ast.Binary:
		left, err := a.rewrite(e.Left)
		if err != nil {
			return nil, err
		}
		right, err := a.rewrite(e.Right)
		if err != nil {
			return nil, err
		}
		return &ast.Binary{Left: left, Op: e.Op, Right: right}, nil
	case *ast.Unary:
		operand, err := a.rewrite(e.Operand)
		if err != nil {
			return nil, err
		}
		return &ast.Unary{Op: e.Op, Operand: operand}, nil
	default:
		return expr, nil
	}
}

func (a *aggExtract) groupIndex(expr ast.Expression) (int, bool) {
	label := fmt.Sprintf("%v", expr)
	for i, g := range a.groups {
		if fmt.Sprintf("%v", g) == label {
			return i, true
		}
	}
	return -1, false
}

type aggPlan struct {
	calls   []plan.AggCall
	groups  []ast.Expression
	cols    []ast.ResultColumn
	having  ast.Expression
	keys    []plan.SortKey
	grouped bool
}

func planAggregates(stmt *ast.SelectStmt) (*aggPlan, error) {
	ex := aggExtract{groups: stmt.GroupBy}

	cols := make([]ast.ResultColumn, len(stmt.Columns))
	for i, c := range stmt.Columns {
		expr, err := ex.rewrite(c.Expr)
		if err != nil {
			return nil, err
		}
		cols[i] = ast.ResultColumn{Expr: expr, Alias: c.Alias}
	}

	var having ast.Expression
	if stmt.Having != nil {
		h, err := ex.rewrite(stmt.Having)
		if err != nil {
			return nil, err
		}
		having = h
	}

	raw, err := sortKeysFor(stmt)
	if err != nil {
		return nil, err
	}

	out := &aggPlan{
		groups:  stmt.GroupBy,
		calls:   ex.calls,
		having:  having,
		keys:    raw,
		cols:    stmt.Columns,
		grouped: ex.found || len(stmt.GroupBy) > 0 || stmt.Having != nil,
	}
	if !out.grouped {
		return out, nil
	}

	out.cols = cols
	out.keys = make([]plan.SortKey, len(raw))
	for i, k := range raw {
		expr, err := ex.rewrite(k.Expr)
		if err != nil {
			return nil, err
		}
		out.keys[i] = plan.SortKey{Expr: expr, Desc: k.Desc}
	}
	out.calls = ex.calls

	for _, c := range out.cols {
		if err := noBareColumns(c.Expr); err != nil {
			return nil, err
		}
	}
	if out.having != nil {
		if err := noBareColumns(out.having); err != nil {
			return nil, err
		}
	}
	for _, k := range out.keys {
		if err := noBareColumns(k.Expr); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func noBareColumns(expr ast.Expression) error {
	switch e := expr.(type) {
	case *ast.ColumnRef:
		return fmt.Errorf("column %v must appear inside an aggregate", e)
	case *ast.Star:
		return fmt.Errorf("* cannot be mixed with aggregates")
	case *ast.Binary:
		if err := noBareColumns(e.Left); err != nil {
			return err
		}
		return noBareColumns(e.Right)
	case *ast.Unary:
		return noBareColumns(e.Operand)
	}
	return nil
}
