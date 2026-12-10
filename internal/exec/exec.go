package exec

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/vatsalpatel/sqlette/internal/ast"
	"github.com/vatsalpatel/sqlette/internal/plan"
	"github.com/vatsalpatel/sqlette/internal/record"
	"github.com/vatsalpatel/sqlette/internal/storage"
	"github.com/vatsalpatel/sqlette/internal/token"
	"github.com/vatsalpatel/sqlette/internal/values"
)

type Operator interface {
	Open() error
	Next() (storage.Row, error)
	Close() error
}
type RowScanner interface {
	Operator
	RowID() int64
}
type accumulator interface {
	add(v values.Value)
	result() values.Value
}

func Scanner(op Operator) (RowScanner, bool) {
	switch o := op.(type) {
	case *seqScan:
		return o, true
	case *indexScan:
		return o, true
	case *filter:
		if o.scanner != nil {
			return o, true
		}
	}
	return nil, false
}

type seqScan struct {
	table  *storage.Table
	cursor storage.Cursor
}

func (s *seqScan) Open() error {
	s.cursor = s.table.Scan()
	return nil
}

func (s *seqScan) Next() (storage.Row, error) {
	if s.cursor.Next() {
		return s.cursor.Row(), nil
	}
	return nil, io.EOF
}

func (s *seqScan) RowID() int64 {
	return s.cursor.RowID()
}

func (s *seqScan) Close() error {
	return s.cursor.Close()
}

type project struct {
	input Operator
	exprs []ast.Expression
	scope Scope
}

func (p *project) Open() error {
	return p.input.Open()
}

func (p *project) Next() (storage.Row, error) {
	row, err := p.input.Next()
	if err != nil {
		return nil, err
	}
	out := make(storage.Row, len(p.exprs))
	for i, expr := range p.exprs {
		v, err := Eval(expr, row, p.scope)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (p *project) Close() error {
	return p.input.Close()
}

type filter struct {
	input   Operator
	scanner RowScanner
	pred    ast.Expression
	scope   Scope
}

func (f *filter) Open() error {
	return f.input.Open()
}

func (f *filter) Next() (storage.Row, error) {
	for {
		row, err := f.input.Next()
		if err != nil {
			return nil, err
		}
		v, err := Eval(f.pred, row, f.scope)
		if err != nil {
			return nil, err
		}
		if truth(v) == 1 {
			return row, nil
		}
	}
}

func (f *filter) RowID() int64 {
	return f.scanner.RowID()
}

func (f *filter) Close() error {
	return f.input.Close()
}

type indexScan struct {
	table     *storage.Table
	ix        *storage.Index
	low, high *storage.Bound
	cursor    storage.Cursor
}

func (i *indexScan) Open() error {
	i.cursor = i.table.IndexScan(i.ix, i.low, i.high)
	return nil
}

func (i *indexScan) Next() (storage.Row, error) {
	if i.cursor.Next() {
		return i.cursor.Row(), nil
	}
	if i.cursor.Err() != nil {
		return nil, i.cursor.Err()
	}
	return nil, io.EOF
}

func (i *indexScan) RowID() int64 { return i.cursor.RowID() }

func (i *indexScan) Close() error { return i.cursor.Close() }

type oneRow struct {
	done bool
}

func (o *oneRow) Open() error { o.done = false; return nil }

func (o *oneRow) Next() (storage.Row, error) {
	if o.done {
		return nil, io.EOF
	}
	o.done = true
	return storage.Row{}, nil
}

func (o *oneRow) Close() error { return nil }

type sortRow struct {
	row  storage.Row
	keys []values.Value
}

type sortKey struct {
	expr ast.Expression
	desc bool
}

type sortOp struct {
	input Operator
	keys  []sortKey
	scope Scope
	rows  []sortRow
	idx   int
}

func (s *sortOp) Open() error {
	if err := s.input.Open(); err != nil {
		return err
	}
	s.rows, s.idx = nil, 0
	for {
		row, err := s.input.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		keys := make([]values.Value, len(s.keys))
		for i, key := range s.keys {
			v, err := Eval(key.expr, row, s.scope)
			if err != nil {
				return err
			}
			keys[i] = v
		}
		s.rows = append(s.rows, sortRow{row: row, keys: keys})
	}
	slices.SortStableFunc(s.rows, func(a, b sortRow) int {
		for i, key := range s.keys {
			if c := values.Compare(a.keys[i], b.keys[i]); c != 0 {
				if key.desc {
					return -c
				}
				return c
			}
		}
		return 0
	})
	return nil
}

func (s *sortOp) Next() (storage.Row, error) {
	if s.idx >= len(s.rows) {
		return nil, io.EOF
	}
	out := s.rows[s.idx].row
	s.idx++
	return out, nil
}

func (s *sortOp) Close() error { return s.input.Close() }

type limitOp struct {
	input   Operator
	count   int64
	offset  int64
	seen    int64
	skipped int64
}

func (l *limitOp) Open() error {
	l.seen, l.skipped = 0, 0
	return l.input.Open()
}

func (l *limitOp) Next() (storage.Row, error) {
	for l.skipped < l.offset {
		if _, err := l.input.Next(); err != nil {
			return nil, err
		}
		l.skipped++
	}
	if l.count >= 0 && l.seen >= l.count {
		return nil, io.EOF
	}
	row, err := l.input.Next()
	if err != nil {
		return nil, err
	}
	l.seen++
	return row, nil
}

func (l *limitOp) Close() error { return l.input.Close() }

type nestedLoop struct {
	left, right Operator
	on          ast.Expression
	scope       Scope
	outer       bool
	rightWidth  int
	leftRow     storage.Row
	rightOpen   bool
	matched     bool
}

func (n *nestedLoop) Open() error {
	n.leftRow = nil
	n.rightOpen = false
	n.matched = false
	return n.left.Open()
}

func (n *nestedLoop) Next() (storage.Row, error) {
	for {
		if n.leftRow == nil {
			row, err := n.left.Next()
			if err != nil {
				return nil, err
			}
			if n.rightOpen {
				if err := n.right.Close(); err != nil {
					return nil, err
				}
			}
			if err := n.right.Open(); err != nil {
				return nil, err
			}
			n.rightOpen = true
			n.leftRow = row
			n.matched = false
		}
		rightRow, err := n.right.Next()
		if err == io.EOF {
			left := n.leftRow
			n.leftRow = nil
			if n.outer && !n.matched {
				out := make(storage.Row, 0, len(left)+n.rightWidth)
				out = append(out, left...)
				for range n.rightWidth {
					out = append(out, values.NewNull())
				}
				return out, nil
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		out := make(storage.Row, 0, len(n.leftRow)+len(rightRow))
		out = append(out, n.leftRow...)
		out = append(out, rightRow...)
		if n.on != nil {
			v, err := Eval(n.on, out, n.scope)
			if err != nil {
				return nil, err
			}
			if truth(v) != 1 {
				continue
			}
		}
		n.matched = true
		return out, nil
	}
}

func (n *nestedLoop) Close() error {
	if n.rightOpen {
		n.rightOpen = false
		if err := n.right.Close(); err != nil {
			return err
		}
	}
	return n.left.Close()
}

type groupState struct {
	key  []values.Value
	accs []accumulator
}

func newAccumulators(calls []plan.AggCall) []accumulator {
	accs := make([]accumulator, len(calls))
	for i, c := range calls {
		accs[i] = newAccumulator(c.Name)
	}
	return accs
}

type aggregateOp struct {
	input  Operator
	groups []ast.Expression
	calls  []plan.AggCall
	scope  Scope
	rows   []storage.Row
	idx    int
	done   bool
}

func (a *aggregateOp) Open() error {
	a.rows, a.idx, a.done = nil, 0, false
	return a.input.Open()
}

func (a *aggregateOp) Next() (storage.Row, error) {
	if !a.done {
		if err := a.build(); err != nil {
			return nil, err
		}
		a.done = true
	}
	if a.idx >= len(a.rows) {
		return nil, io.EOF
	}
	row := a.rows[a.idx]
	a.idx++
	return row, nil
}

func (a *aggregateOp) build() error {
	index := map[string]int{}
	var groups []*groupState

	for {
		row, err := a.input.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		key := make([]values.Value, len(a.groups))
		for i, g := range a.groups {
			v, err := Eval(g, row, a.scope)
			if err != nil {
				return err
			}
			key[i] = v
		}
		hash := string(record.Encode(groupHash(key)))
		slot, ok := index[hash]
		if !ok {
			slot = len(groups)
			index[hash] = slot
			groups = append(groups, &groupState{key: key, accs: newAccumulators(a.calls)})
		}
		for i, c := range a.calls {
			if c.Star {
				groups[slot].accs[i].add(values.NewInteger(1))
				continue
			}
			v, err := Eval(c.Arg, row, a.scope)
			if err != nil {
				return err
			}
			groups[slot].accs[i].add(v)
		}
	}

	if len(a.groups) == 0 && len(groups) == 0 {
		groups = append(groups, &groupState{accs: newAccumulators(a.calls)})
	}

	for _, g := range groups {
		out := make(storage.Row, 0, len(g.key)+len(g.accs))
		out = append(out, g.key...)
		for _, acc := range g.accs {
			out = append(out, acc.result())
		}
		a.rows = append(a.rows, out)
	}
	return nil
}

func groupHash(key []values.Value) []values.Value {
	out := make([]values.Value, len(key))
	for i, v := range key {
		if v.Type == values.Real && !math.IsInf(v.Real, 0) && v.Real == math.Trunc(v.Real) {
			out[i] = values.NewInteger(int64(v.Real))
			continue
		}
		out[i] = v
	}
	return out
}

func (a *aggregateOp) Close() error { return a.input.Close() }

func newAccumulator(name string) accumulator {
	switch name {
	case "count":
		return &countAcc{}
	case "sum":
		return &sumAcc{}
	case "avg":
		return &avgAcc{}
	case "min":
		return &extremeAcc{want: -1}
	case "max":
		return &extremeAcc{want: 1}
	default:
		return &countAcc{}
	}
}

type countAcc struct{ n int64 }

func (c *countAcc) add(v values.Value) {
	if v.Type != values.Null {
		c.n++
	}
}
func (c *countAcc) result() values.Value { return values.NewInteger(c.n) }

type sumAcc struct {
	total values.Value
	seen  bool
}

func (s *sumAcc) add(v values.Value) {
	if v.Type == values.Null {
		return
	}
	if !s.seen {
		s.total, s.seen = values.NewInteger(0), true
	}
	s.total = values.Add(s.total, v)
}
func (s *sumAcc) result() values.Value {
	if !s.seen {
		return values.NewNull()
	}
	return s.total
}

type avgAcc struct {
	sum sumAcc
	n   int64
}

func (a *avgAcc) add(v values.Value) {
	if v.Type == values.Null {
		return
	}
	a.sum.add(v)
	a.n++
}
func (a *avgAcc) result() values.Value {
	if a.n == 0 {
		return values.NewNull()
	}
	return values.Div(a.sum.result(), values.NewReal(float64(a.n)))
}

type extremeAcc struct {
	best values.Value
	has  bool
	want int
}

func (e *extremeAcc) add(v values.Value) {
	if v.Type == values.Null {
		return
	}
	if !e.has || values.Compare(v, e.best)*e.want > 0 {
		e.best, e.has = v, true
	}
}
func (e *extremeAcc) result() values.Value {
	if !e.has {
		return values.NewNull()
	}
	return e.best
}

func evalBound(b *plan.Bound) (*storage.Bound, error) {
	if b == nil {
		return nil, nil
	}
	v, err := EvalConst(b.Value)
	if err != nil {
		return nil, err
	}
	return &storage.Bound{Value: v, Inclusive: b.Inclusive}, nil
}

func Build(node plan.Node, store *storage.Store) (Operator, Scope, error) {
	switch n := node.(type) {
	case *plan.SeqScan:
		tbl, ok := store.Table(n.Table)
		if !ok {
			return nil, nil, fmt.Errorf("table %s not found", n.Table)
		}
		return &seqScan{table: tbl}, scanScope(n.Table, n.Alias, n.Columns), nil
	case *plan.Project:
		child, scope, err := Build(n.Input, store)
		if err != nil {
			return nil, nil, err
		}
		exprs, out, err := bindColumns(n.Columns, scope)
		if err != nil {
			return nil, nil, err
		}
		return &project{input: child, exprs: exprs, scope: scope}, out, nil
	case *plan.Filter:
		child, scope, err := Build(n.Input, store)
		if err != nil {
			return nil, nil, err
		}
		if err := validate(n.Predicate, scope); err != nil {
			return nil, nil, err
		}
		f := &filter{input: child, pred: n.Predicate, scope: scope}
		f.scanner, _ = Scanner(child)
		return f, scope, nil
	case *plan.IndexScan:
		tbl, ok := store.Table(n.Table)
		if !ok {
			return nil, nil, fmt.Errorf("table %s not found", n.Table)
		}
		ix, ok := store.Index(n.Index)
		if !ok {
			return nil, nil, fmt.Errorf("index %s not found", n.Index)
		}
		low, err := evalBound(n.Low)
		if err != nil {
			return nil, nil, err
		}
		high, err := evalBound(n.High)
		if err != nil {
			return nil, nil, err
		}
		return &indexScan{table: tbl, ix: ix, low: low, high: high}, scanScope(n.Table, n.Alias, n.Columns), nil
	case *plan.OneRow:
		return &oneRow{}, Scope{}, nil
	case *plan.Sort:
		child, scope, err := Build(n.Input, store)
		if err != nil {
			return nil, nil, err
		}
		keys := make([]sortKey, len(n.Keys))
		for i, key := range n.Keys {
			if err := validate(key.Expr, scope); err != nil {
				return nil, nil, err
			}
			keys[i] = sortKey{expr: key.Expr, desc: key.Desc}
		}
		return &sortOp{input: child, keys: keys, scope: scope}, scope, nil
	case *plan.Limit:
		child, scope, err := Build(n.Input, store)
		if err != nil {
			return nil, nil, err
		}
		return &limitOp{input: child, count: n.Count, offset: n.Offset}, scope, nil
	case *plan.Join:
		left, leftScope, err := Build(n.Left, store)
		if err != nil {
			return nil, nil, err
		}
		right, rightScope, err := Build(n.Right, store)
		if err != nil {
			return nil, nil, err
		}
		scope := make(Scope, 0, len(leftScope)+len(rightScope))
		scope = append(scope, leftScope...)
		scope = append(scope, rightScope...)

		nl := &nestedLoop{left: left, right: right, scope: scope, rightWidth: len(rightScope), outer: n.Type == ast.LeftJoin}
		if n.On != nil {
			if err := validate(n.On, scope); err != nil {
				return nil, nil, err
			}
			nl.on = n.On
		}
		return nl, scope, nil
	case *plan.Aggregate:
		child, scope, err := Build(n.Input, store)
		if err != nil {
			return nil, nil, err
		}
		out := make(Scope, 0, len(n.Aggs)+len(n.GroupBy))
		for _, g := range n.GroupBy {
			if err := validate(g, scope); err != nil {
				return nil, nil, err
			}
			out = append(out, Column{Name: fmt.Sprintf("%v", g)})
		}
		for _, a := range n.Aggs {
			if a.Arg != nil {
				if err := validate(a.Arg, scope); err != nil {
					return nil, nil, err
				}
			}
			out = append(out, Column{Name: a.Label})
		}
		return &aggregateOp{input: child, groups: n.GroupBy, calls: n.Aggs, scope: scope}, out, nil
	default:
		return nil, nil, fmt.Errorf("unknown plan node %T", node)
	}
}

func bindColumns(cols []ast.ResultColumn, in Scope) ([]ast.Expression, Scope, error) {
	var exprs []ast.Expression
	var out Scope
	for _, col := range cols {
		switch expr := col.Expr.(type) {
		case *ast.Star:
			idxs, err := in.Expand(expr)
			if err != nil {
				return nil, nil, err
			}
			for _, idx := range idxs {
				exprs = append(exprs, &ast.ColumnRef{Table: in[idx].Table, Name: in[idx].Name})
				out = append(out, in[idx])
			}
		case *ast.ColumnRef:
			i, err := in.Resolve(expr)
			if err != nil {
				return nil, nil, err
			}
			exprs = append(exprs, expr)
			if col.Alias != "" {
				out = append(out, Column{Name: col.Alias})
			} else {
				out = append(out, in[i])
			}
		default:
			if err := validate(col.Expr, in); err != nil {
				return nil, nil, err
			}
			exprs = append(exprs, col.Expr)
			name := col.Alias
			if name == "" {
				name = fmt.Sprintf("%v", col.Expr)
			}
			out = append(out, Column{Name: name})
		}
	}
	return exprs, out, nil
}

func Eval(pred ast.Expression, row storage.Row, scope Scope) (values.Value, error) {
	switch pred := pred.(type) {
	case *ast.Literal:
		return EvalConst(pred)
	case *ast.ColumnRef:
		idx, err := scope.Resolve(pred)
		if err != nil {
			return values.NewNull(), err
		}
		return row[idx], nil
	case *ast.Unary:
		switch pred.Op {
		case token.NOT:
			op, err := Eval(pred.Operand, row, scope)
			if err != nil {
				return values.NewNull(), err
			}
			return not3(op), nil
		case token.MINUS:
			op, err := Eval(pred.Operand, row, scope)
			if err != nil {
				return values.NewNull(), err
			}
			return values.Sub(values.NewInteger(0), op), nil
		default:
			return values.NewNull(), fmt.Errorf("unknown unary operator %s", pred.Op)
		}
	case *ast.Binary:
		l, err := Eval(pred.Left, row, scope)
		if err != nil {
			return values.NewNull(), err
		}
		r, err := Eval(pred.Right, row, scope)
		if err != nil {
			return values.NewNull(), err
		}
		switch pred.Op {
		case token.EQ, token.NEQ, token.LT, token.LTE, token.GT, token.GTE:
			return evalCompare(l, r, pred.Op), nil
		case token.AND:
			return and3(l, r), nil
		case token.OR:
			return or3(l, r), nil
		case token.CONCAT:
			return values.Concat(l, r), nil
		case token.PLUS:
			return values.Add(l, r), nil
		case token.MINUS:
			return values.Sub(l, r), nil
		case token.STAR:
			return values.Mul(l, r), nil
		case token.SLASH:
			return values.Div(l, r), nil
		case token.PERCENT:
			return values.Mod(l, r), nil
		case token.IS:
			if l.Type == values.Null || r.Type == values.Null {
				if l.Type == values.Null && r.Type == values.Null {
					return values.NewInteger(1), nil
				}
				return values.NewInteger(0), nil
			}
			return evalCompare(l, r, token.EQ), nil
		default:
			return values.NewNull(), fmt.Errorf("unknown binary operator %s", pred.Op)
		}
	case *ast.Slot:
		if pred.Index >= len(row) {
			return values.NewNull(), fmt.Errorf("slot %d out of range", pred.Index)
		}
		return row[pred.Index], nil
	default:
		return values.NewNull(), fmt.Errorf("unknown predicate %T", pred)
	}
}

func evalCompare(a, b values.Value, op token.Kind) values.Value {
	if a.Type == values.Null || b.Type == values.Null {
		return values.NewNull()
	}

	compare := values.Compare(a, b)
	var ok bool
	switch op {
	case token.EQ:
		ok = compare == 0
	case token.NEQ:
		ok = compare != 0
	case token.LT:
		ok = compare < 0
	case token.LTE:
		ok = compare <= 0
	case token.GT:
		ok = compare > 0
	case token.GTE:
		ok = compare >= 0
	default:
		return values.NewNull()
	}
	if ok {
		return values.NewInteger(1)
	}
	return values.NewInteger(0)
}

func truth(v values.Value) int {
	if v.Type == values.Null {
		return -1
	}
	if v.Type == values.Integer && v.Int != 0 {
		return 1
	}
	return 0
}

func and3(l, r values.Value) values.Value {
	if truth(l) == 0 || truth(r) == 0 {
		return values.NewInteger(0)
	} else if truth(l) == 1 && truth(r) == 1 {
		return values.NewInteger(1)
	}
	return values.NewNull()

}

func or3(l, r values.Value) values.Value {
	if truth(l) == 1 || truth(r) == 1 {
		return values.NewInteger(1)
	} else if truth(l) == 0 && truth(r) == 0 {
		return values.NewInteger(0)
	}
	return values.NewNull()
}

func not3(l values.Value) values.Value {
	switch truth(l) {
	case 0:
		return values.NewInteger(1)
	case 1:
		return values.NewInteger(0)
	default:
		return values.NewNull()
	}
}

func EvalConst(expr ast.Expression) (values.Value, error) {
	if u, ok := expr.(*ast.Unary); ok && u.Op == token.MINUS {
		v, err := EvalConst(u.Operand)
		if err != nil {
			return values.Value{}, err
		}
		return values.Sub(values.NewInteger(0), v), nil
	}
	lit, ok := expr.(*ast.Literal)
	if !ok {
		return values.Value{}, fmt.Errorf("expected literal, got %T", expr)
	}
	switch lit.Kind {
	case token.INT:
		n, err := strconv.ParseInt(lit.Value, 10, 64)
		if err != nil {
			return values.Value{}, err
		}
		return values.NewInteger(n), nil
	case token.FLOAT:
		f, err := strconv.ParseFloat(lit.Value, 64)
		if err != nil {
			return values.Value{}, err
		}
		return values.NewReal(f), nil
	case token.STRING:
		return values.NewText(lit.Value), nil
	case token.NULL:
		return values.NewNull(), nil
	default:
		return values.Value{}, fmt.Errorf("unknown literal kind %s", lit.Kind)
	}
}

func validate(expr ast.Expression, in Scope) error {
	switch e := expr.(type) {
	case *ast.ColumnRef:
		_, err := in.Resolve(e)
		return err
	case *ast.Binary:
		if err := validate(e.Left, in); err != nil {
			return err
		}
		return validate(e.Right, in)
	case *ast.Unary:
		return validate(e.Operand, in)
	case *ast.FuncCall:
		return fmt.Errorf("aggregate function %s not supported", e.Name)
	case *ast.Slot:
		return nil
	}
	return nil
}
