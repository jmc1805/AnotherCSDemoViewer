package jinja

import (
	"fmt"
	"strconv"
)

// ── AST ──────────────────────────────────────────────────────────────────

type node interface{}

type textNode struct{ text string }

type outputNode struct {
	expr expr
	line int
}

type ifBranch struct {
	cond expr
	body []node
}

type ifNode struct {
	branches []ifBranch
	elseBody []node
}

type forNode struct {
	targets  []string
	iter     expr
	body     []node
	elseBody []node
	line     int
}

type setNode struct {
	name string
	val  expr
}

type blockNode struct {
	name string
	body []node
}

type extendsNode struct{ parent expr }

// expressions

type expr interface{}

type constExpr struct{ val any }
type nameExpr struct {
	name string
	line int
}
type listExpr struct{ items []expr }
type dictExpr struct{ keys, vals []expr }
type getattrExpr struct {
	obj  expr
	attr string
}
type getitemExpr struct{ obj, key expr }
type sliceExpr struct {
	obj              expr
	start, stop, stp expr
}
type callExpr struct {
	fn     expr
	args   []expr
	kwargs []kwarg
}
type kwarg struct {
	name string
	val  expr
}
type filterExpr struct {
	val    expr
	name   string
	args   []expr
	kwargs []kwarg
	line   int
}
type testExpr struct {
	val  expr
	name string
	neg  bool
}
type unaryExpr struct {
	op  string // "-", "+", "not"
	val expr
}
type binExpr struct {
	op   string
	l, r expr
}
type compareExpr struct {
	first expr
	ops   []string
	rest  []expr
}
type condExpr struct {
	test, then, els expr // els may be nil
}

// ── Template-level parsing ───────────────────────────────────────────────

type parser struct {
	name   string
	pieces []piece
	pos    int
}

func parseTemplate(name string, pieces []piece) ([]node, error) {
	p := &parser{name: name, pieces: pieces}
	body, end, err := p.parseBody(nil)
	if err != nil {
		return nil, err
	}
	if end != "" {
		return nil, fmt.Errorf("%s: unexpected {%% %s %%}", name, end)
	}
	return body, nil
}

// parseBody parses nodes until a statement whose keyword is in stop (left
// unconsumed apart from its keyword token being peeked) or the end.
func (p *parser) parseBody(stop map[string]bool) ([]node, string, error) {
	var out []node
	for p.pos < len(p.pieces) {
		pc := p.pieces[p.pos]
		switch pc.kind {
		case pieceText:
			out = append(out, &textNode{pc.text})
			p.pos++
		case pieceOutput:
			ts := &tokStream{name: p.name, toks: pc.tokens}
			e, err := ts.parseExpression(true)
			if err != nil {
				return nil, "", err
			}
			if err := ts.expectEOF(); err != nil {
				return nil, "", err
			}
			out = append(out, &outputNode{expr: e, line: pc.line})
			p.pos++
		case pieceStmt:
			if len(pc.tokens) == 0 || pc.tokens[0].kind != tokName {
				return nil, "", fmt.Errorf("%s:%d: empty or malformed statement", p.name, pc.line)
			}
			kw := pc.tokens[0].val
			if stop[kw] {
				return out, kw, nil
			}
			n, err := p.parseStatement(pc)
			if err != nil {
				return nil, "", err
			}
			out = append(out, n)
		}
	}
	return out, "", nil
}

func (p *parser) parseStatement(pc piece) (node, error) {
	ts := &tokStream{name: p.name, toks: pc.tokens, pos: 1}
	kw := pc.tokens[0].val
	switch kw {
	case "if":
		return p.parseIf(ts)
	case "for":
		return p.parseFor(ts, pc.line)
	case "set":
		name, err := ts.expectName()
		if err != nil {
			return nil, err
		}
		if err := ts.expectOp("="); err != nil {
			return nil, err
		}
		val, err := ts.parseExpression(true)
		if err != nil {
			return nil, err
		}
		if err := ts.expectEOF(); err != nil {
			return nil, err
		}
		p.pos++
		return &setNode{name: name, val: val}, nil
	case "block":
		name, err := ts.expectName()
		if err != nil {
			return nil, err
		}
		if err := ts.expectEOF(); err != nil {
			return nil, err
		}
		p.pos++
		body, end, err := p.parseBody(map[string]bool{"endblock": true})
		if err != nil {
			return nil, err
		}
		if end != "endblock" {
			return nil, fmt.Errorf("%s: block %q is never closed", p.name, name)
		}
		p.pos++
		return &blockNode{name: name, body: body}, nil
	case "extends":
		parent, err := ts.parseExpression(true)
		if err != nil {
			return nil, err
		}
		if err := ts.expectEOF(); err != nil {
			return nil, err
		}
		p.pos++
		return &extendsNode{parent: parent}, nil
	}
	return nil, fmt.Errorf("%s:%d: unsupported statement %q", p.name, pc.line, kw)
}

func (p *parser) parseIf(ts *tokStream) (node, error) {
	n := &ifNode{}
	cond, err := ts.parseExpression(true)
	if err != nil {
		return nil, err
	}
	if err := ts.expectEOF(); err != nil {
		return nil, err
	}
	p.pos++
	stop := map[string]bool{"elif": true, "else": true, "endif": true}
	for {
		body, end, err := p.parseBody(stop)
		if err != nil {
			return nil, err
		}
		if cond != nil {
			n.branches = append(n.branches, ifBranch{cond: cond, body: body})
		} else {
			n.elseBody = body
		}
		pc := p.pieces[min(p.pos, len(p.pieces)-1)]
		switch end {
		case "elif":
			ts := &tokStream{name: p.name, toks: pc.tokens, pos: 1}
			cond, err = ts.parseExpression(true)
			if err != nil {
				return nil, err
			}
			if err := ts.expectEOF(); err != nil {
				return nil, err
			}
			p.pos++
		case "else":
			cond = nil
			p.pos++
			stop = map[string]bool{"endif": true}
		case "endif":
			p.pos++
			return n, nil
		default:
			return nil, fmt.Errorf("%s: if is never closed", p.name)
		}
	}
}

func (p *parser) parseFor(ts *tokStream, line int) (node, error) {
	n := &forNode{line: line}
	for {
		name, err := ts.expectName()
		if err != nil {
			return nil, err
		}
		n.targets = append(n.targets, name)
		if !ts.acceptOp(",") {
			break
		}
	}
	if !ts.acceptName("in") {
		return nil, fmt.Errorf("%s:%d: expected 'in' in for loop", p.name, line)
	}
	iter, err := ts.parseExpression(false)
	if err != nil {
		return nil, err
	}
	n.iter = iter
	if err := ts.expectEOF(); err != nil {
		return nil, err
	}
	p.pos++
	body, end, err := p.parseBody(map[string]bool{"else": true, "endfor": true})
	if err != nil {
		return nil, err
	}
	n.body = body
	if end == "else" {
		p.pos++
		body, end, err = p.parseBody(map[string]bool{"endfor": true})
		if err != nil {
			return nil, err
		}
		n.elseBody = body
	}
	if end != "endfor" {
		return nil, fmt.Errorf("%s:%d: for is never closed", p.name, line)
	}
	p.pos++
	return n, nil
}

// ── Expression parsing (Jinja's precedence, parser.py) ───────────────────

type tokStream struct {
	name string
	toks []token
	pos  int
}

func (ts *tokStream) peek() token { return ts.toks[ts.pos] }
func (ts *tokStream) next() token {
	t := ts.toks[ts.pos]
	if t.kind != tokEOF {
		ts.pos++
	}
	return t
}
func (ts *tokStream) isOp(op string) bool {
	t := ts.peek()
	return t.kind == tokOp && t.val == op
}
func (ts *tokStream) isName(n string) bool {
	t := ts.peek()
	return t.kind == tokName && t.val == n
}
func (ts *tokStream) acceptOp(op string) bool {
	if ts.isOp(op) {
		ts.pos++
		return true
	}
	return false
}
func (ts *tokStream) acceptName(n string) bool {
	if ts.isName(n) {
		ts.pos++
		return true
	}
	return false
}
func (ts *tokStream) errorf(format string, args ...any) error {
	return fmt.Errorf("%s:%d: %s", ts.name, ts.peek().line, fmt.Sprintf(format, args...))
}
func (ts *tokStream) expectOp(op string) error {
	if !ts.acceptOp(op) {
		return ts.errorf("expected %q, got %s", op, ts.peek())
	}
	return nil
}
func (ts *tokStream) expectName() (string, error) {
	t := ts.peek()
	if t.kind != tokName {
		return "", ts.errorf("expected a name, got %s", t)
	}
	ts.pos++
	return t.val, nil
}
func (ts *tokStream) expectEOF() error {
	if ts.peek().kind != tokEOF {
		return ts.errorf("unexpected %s", ts.peek())
	}
	return nil
}

func (ts *tokStream) parseExpression(withCond bool) (expr, error) {
	if withCond {
		return ts.parseCondExpr()
	}
	return ts.parseOr()
}

func (ts *tokStream) parseCondExpr() (expr, error) {
	e1, err := ts.parseOr()
	if err != nil {
		return nil, err
	}
	for ts.acceptName("if") {
		test, err := ts.parseOr()
		if err != nil {
			return nil, err
		}
		var els expr
		if ts.acceptName("else") {
			els, err = ts.parseCondExpr()
			if err != nil {
				return nil, err
			}
		}
		e1 = &condExpr{test: test, then: e1, els: els}
	}
	return e1, nil
}

func (ts *tokStream) parseOr() (expr, error) {
	l, err := ts.parseAnd()
	if err != nil {
		return nil, err
	}
	for ts.acceptName("or") {
		r, err := ts.parseAnd()
		if err != nil {
			return nil, err
		}
		l = &binExpr{op: "or", l: l, r: r}
	}
	return l, nil
}

func (ts *tokStream) parseAnd() (expr, error) {
	l, err := ts.parseNot()
	if err != nil {
		return nil, err
	}
	for ts.acceptName("and") {
		r, err := ts.parseNot()
		if err != nil {
			return nil, err
		}
		l = &binExpr{op: "and", l: l, r: r}
	}
	return l, nil
}

func (ts *tokStream) parseNot() (expr, error) {
	if ts.acceptName("not") {
		v, err := ts.parseNot()
		if err != nil {
			return nil, err
		}
		return &unaryExpr{op: "not", val: v}, nil
	}
	return ts.parseCompare()
}

func (ts *tokStream) parseCompare() (expr, error) {
	first, err := ts.parseMath1()
	if err != nil {
		return nil, err
	}
	c := &compareExpr{first: first}
	for {
		t := ts.peek()
		var op string
		switch {
		case t.kind == tokOp && (t.val == "==" || t.val == "!=" || t.val == "<" || t.val == "<=" || t.val == ">" || t.val == ">="):
			op = t.val
			ts.pos++
		case t.kind == tokName && t.val == "in":
			op = "in"
			ts.pos++
		case t.kind == tokName && t.val == "not" && ts.pos+1 < len(ts.toks) &&
			ts.toks[ts.pos+1].kind == tokName && ts.toks[ts.pos+1].val == "in":
			op = "notin"
			ts.pos += 2
		}
		if op == "" {
			break
		}
		r, err := ts.parseMath1()
		if err != nil {
			return nil, err
		}
		c.ops = append(c.ops, op)
		c.rest = append(c.rest, r)
	}
	if len(c.ops) == 0 {
		return first, nil
	}
	return c, nil
}

func (ts *tokStream) parseMath1() (expr, error) {
	l, err := ts.parseConcat()
	if err != nil {
		return nil, err
	}
	for ts.isOp("+") || ts.isOp("-") {
		op := ts.next().val
		r, err := ts.parseConcat()
		if err != nil {
			return nil, err
		}
		l = &binExpr{op: op, l: l, r: r}
	}
	return l, nil
}

func (ts *tokStream) parseConcat() (expr, error) {
	l, err := ts.parseMath2()
	if err != nil {
		return nil, err
	}
	for ts.acceptOp("~") {
		r, err := ts.parseMath2()
		if err != nil {
			return nil, err
		}
		l = &binExpr{op: "~", l: l, r: r}
	}
	return l, nil
}

func (ts *tokStream) parseMath2() (expr, error) {
	l, err := ts.parsePow()
	if err != nil {
		return nil, err
	}
	for ts.isOp("*") || ts.isOp("/") || ts.isOp("//") || ts.isOp("%") {
		op := ts.next().val
		r, err := ts.parsePow()
		if err != nil {
			return nil, err
		}
		l = &binExpr{op: op, l: l, r: r}
	}
	return l, nil
}

func (ts *tokStream) parsePow() (expr, error) {
	l, err := ts.parseUnary(true)
	if err != nil {
		return nil, err
	}
	for ts.acceptOp("**") {
		r, err := ts.parseUnary(true)
		if err != nil {
			return nil, err
		}
		l = &binExpr{op: "**", l: l, r: r}
	}
	return l, nil
}

func (ts *tokStream) parseUnary(withFilter bool) (expr, error) {
	var n expr
	var err error
	switch {
	case ts.isOp("-"):
		ts.pos++
		v, err := ts.parseUnary(false)
		if err != nil {
			return nil, err
		}
		n = &unaryExpr{op: "-", val: v}
	case ts.isOp("+"):
		ts.pos++
		v, err := ts.parseUnary(false)
		if err != nil {
			return nil, err
		}
		n = &unaryExpr{op: "+", val: v}
	default:
		n, err = ts.parsePrimary()
		if err != nil {
			return nil, err
		}
	}
	n, err = ts.parsePostfix(n)
	if err != nil {
		return nil, err
	}
	if withFilter {
		n, err = ts.parseFilterExpr(n)
	}
	return n, err
}

func (ts *tokStream) parsePrimary() (expr, error) {
	t := ts.peek()
	switch t.kind {
	case tokName:
		ts.pos++
		switch t.val {
		case "true", "True":
			return &constExpr{true}, nil
		case "false", "False":
			return &constExpr{false}, nil
		case "none", "None":
			return &constExpr{nil}, nil
		}
		return &nameExpr{name: t.val, line: t.line}, nil
	case tokString:
		ts.pos++
		s := t.val
		// adjacent string literals concatenate, as in Python
		for ts.peek().kind == tokString {
			s += ts.next().val
		}
		return &constExpr{s}, nil
	case tokInt:
		ts.pos++
		i, err := strconv.ParseInt(t.val, 10, 64)
		if err != nil {
			return nil, ts.errorf("bad integer %q", t.val)
		}
		return &constExpr{i}, nil
	case tokFloat:
		ts.pos++
		f, err := strconv.ParseFloat(t.val, 64)
		if err != nil {
			return nil, ts.errorf("bad float %q", t.val)
		}
		return &constExpr{f}, nil
	case tokOp:
		switch t.val {
		case "(":
			ts.pos++
			if ts.acceptOp(")") {
				return &listExpr{}, nil
			}
			first, err := ts.parseExpression(true)
			if err != nil {
				return nil, err
			}
			if ts.isOp(",") {
				items := []expr{first}
				for ts.acceptOp(",") {
					if ts.isOp(")") {
						break
					}
					e, err := ts.parseExpression(true)
					if err != nil {
						return nil, err
					}
					items = append(items, e)
				}
				if err := ts.expectOp(")"); err != nil {
					return nil, err
				}
				return &listExpr{items: items}, nil
			}
			if err := ts.expectOp(")"); err != nil {
				return nil, err
			}
			return first, nil
		case "[":
			ts.pos++
			l := &listExpr{}
			for !ts.isOp("]") {
				if len(l.items) > 0 {
					if err := ts.expectOp(","); err != nil {
						return nil, err
					}
					if ts.isOp("]") {
						break
					}
				}
				e, err := ts.parseExpression(true)
				if err != nil {
					return nil, err
				}
				l.items = append(l.items, e)
			}
			ts.pos++
			return l, nil
		case "{":
			ts.pos++
			d := &dictExpr{}
			for !ts.isOp("}") {
				if len(d.keys) > 0 {
					if err := ts.expectOp(","); err != nil {
						return nil, err
					}
					if ts.isOp("}") {
						break
					}
				}
				k, err := ts.parseExpression(true)
				if err != nil {
					return nil, err
				}
				if err := ts.expectOp(":"); err != nil {
					return nil, err
				}
				v, err := ts.parseExpression(true)
				if err != nil {
					return nil, err
				}
				d.keys = append(d.keys, k)
				d.vals = append(d.vals, v)
			}
			ts.pos++
			return d, nil
		}
	}
	return nil, ts.errorf("unexpected %s", t)
}

func (ts *tokStream) parsePostfix(n expr) (expr, error) {
	for {
		switch {
		case ts.isOp("."):
			ts.pos++
			t := ts.next()
			switch t.kind {
			case tokName:
				n = &getattrExpr{obj: n, attr: t.val}
			case tokInt:
				i, _ := strconv.ParseInt(t.val, 10, 64)
				n = &getitemExpr{obj: n, key: &constExpr{i}}
			default:
				return nil, ts.errorf("expected attribute name, got %s", t)
			}
		case ts.isOp("["):
			ts.pos++
			var err error
			n, err = ts.parseSubscript(n)
			if err != nil {
				return nil, err
			}
		case ts.isOp("("):
			ts.pos++
			args, kwargs, err := ts.parseCallArgs()
			if err != nil {
				return nil, err
			}
			n = &callExpr{fn: n, args: args, kwargs: kwargs}
		default:
			return n, nil
		}
	}
}

func (ts *tokStream) parseSubscript(obj expr) (expr, error) {
	var parts [3]expr
	idx := 0
	isSlice := false
	for !ts.isOp("]") {
		if ts.acceptOp(":") {
			isSlice = true
			idx++
			if idx > 2 {
				return nil, ts.errorf("too many ':' in subscript")
			}
			continue
		}
		e, err := ts.parseExpression(true)
		if err != nil {
			return nil, err
		}
		parts[idx] = e
	}
	ts.pos++
	if !isSlice {
		if parts[0] == nil {
			return nil, ts.errorf("empty subscript")
		}
		return &getitemExpr{obj: obj, key: parts[0]}, nil
	}
	return &sliceExpr{obj: obj, start: parts[0], stop: parts[1], stp: parts[2]}, nil
}

func (ts *tokStream) parseCallArgs() ([]expr, []kwarg, error) {
	var args []expr
	var kwargs []kwarg
	for !ts.isOp(")") {
		if len(args)+len(kwargs) > 0 {
			if err := ts.expectOp(","); err != nil {
				return nil, nil, err
			}
			if ts.isOp(")") {
				break
			}
		}
		t := ts.peek()
		if t.kind == tokName && ts.pos+1 < len(ts.toks) && ts.toks[ts.pos+1].kind == tokOp && ts.toks[ts.pos+1].val == "=" {
			ts.pos += 2
			v, err := ts.parseExpression(true)
			if err != nil {
				return nil, nil, err
			}
			kwargs = append(kwargs, kwarg{name: t.val, val: v})
			continue
		}
		e, err := ts.parseExpression(true)
		if err != nil {
			return nil, nil, err
		}
		args = append(args, e)
	}
	ts.pos++
	return args, kwargs, nil
}

func (ts *tokStream) parseFilterExpr(n expr) (expr, error) {
	for {
		switch {
		case ts.isOp("|"):
			ts.pos++
			t := ts.peek()
			name, err := ts.expectName()
			if err != nil {
				return nil, err
			}
			f := &filterExpr{val: n, name: name, line: t.line}
			if ts.acceptOp("(") {
				f.args, f.kwargs, err = ts.parseCallArgs()
				if err != nil {
					return nil, err
				}
			}
			n = f
		case ts.isName("is"):
			ts.pos++
			neg := ts.acceptName("not")
			name, err := ts.expectName()
			if err != nil {
				return nil, err
			}
			n = &testExpr{val: n, name: name, neg: neg}
		case ts.isOp("("):
			ts.pos++
			args, kwargs, err := ts.parseCallArgs()
			if err != nil {
				return nil, err
			}
			n = &callExpr{fn: n, args: args, kwargs: kwargs}
		default:
			return n, nil
		}
	}
}
