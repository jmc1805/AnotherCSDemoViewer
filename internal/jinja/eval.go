package jinja

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

func (r *renderer) eval(e expr, sc *scope) (any, error) {
	switch x := e.(type) {
	case *constExpr:
		return x.val, nil
	case *nameExpr:
		if v, ok := sc.lookup(x.name); ok {
			return v, nil
		}
		if v, ok := r.ctx[x.name]; ok {
			return v, nil
		}
		if v, ok := r.env.Globals[x.name]; ok {
			return v, nil
		}
		return Undefined{Hint: fmt.Sprintf("'%s'", x.name)}, nil
	case *listExpr:
		out := make([]any, len(x.items))
		for i, it := range x.items {
			v, err := r.eval(it, sc)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case *dictExpr:
		d := pyval.NewDict()
		for i := range x.keys {
			k, err := r.eval(x.keys[i], sc)
			if err != nil {
				return nil, err
			}
			v, err := r.eval(x.vals[i], sc)
			if err != nil {
				return nil, err
			}
			ks, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("unsupported: non-string dict key %s", pyval.Repr(k))
			}
			d.Set(ks, v)
		}
		return d, nil
	case *getattrExpr:
		obj, err := r.eval(x.obj, sc)
		if err != nil {
			return nil, err
		}
		return getattr(obj, x.attr)
	case *getitemExpr:
		obj, err := r.eval(x.obj, sc)
		if err != nil {
			return nil, err
		}
		key, err := r.eval(x.key, sc)
		if err != nil {
			return nil, err
		}
		return getitem(obj, key)
	case *sliceExpr:
		return r.evalSlice(x, sc)
	case *callExpr:
		fn, err := r.eval(x.fn, sc)
		if err != nil {
			return nil, err
		}
		args, kwargs, err := r.evalArgs(x.args, x.kwargs, sc)
		if err != nil {
			return nil, err
		}
		switch f := fn.(type) {
		case Func:
			return f(args, kwargs)
		case func(args []any, kwargs *pyval.Dict) (any, error):
			return f(args, kwargs)
		case Undefined:
			return nil, f.err()
		}
		return nil, fmt.Errorf("TypeError: %s object is not callable", typeName(fn))
	case *filterExpr:
		val, err := r.eval(x.val, sc)
		if err != nil {
			return nil, err
		}
		f, ok := r.env.Filters[x.name]
		if !ok {
			return nil, fmt.Errorf("TemplateAssertionError: no filter named %q", x.name)
		}
		args, kwargs, err := r.evalArgs(x.args, x.kwargs, sc)
		if err != nil {
			return nil, err
		}
		return f(val, args, kwargs)
	case *testExpr:
		val, err := r.eval(x.val, sc)
		if err != nil {
			return nil, err
		}
		var res bool
		switch x.name {
		case "none":
			res = val == nil
		case "defined":
			_, u := val.(Undefined)
			res = !u
		case "undefined":
			_, res = val.(Undefined)
		case "string":
			_, res = val.(string)
		case "number":
			_, isF := val.(float64)
			_, isI := pyval.AsInt(val)
			res = isF || isI
		default:
			return nil, fmt.Errorf("TemplateAssertionError: no test named %q", x.name)
		}
		return res != x.neg, nil
	case *unaryExpr:
		val, err := r.eval(x.val, sc)
		if err != nil {
			return nil, err
		}
		switch x.op {
		case "not":
			return !truthy(val), nil
		case "-":
			if i, ok := asInt(val); ok {
				return -i, nil
			}
			if f, ok := val.(float64); ok {
				return -f, nil
			}
			if u, ok := val.(Undefined); ok {
				return nil, u.err()
			}
			return nil, fmt.Errorf("TypeError: bad operand type for unary -: %s", typeName(val))
		default:
			if _, ok := asNumber(val); ok {
				return val, nil
			}
			return nil, fmt.Errorf("TypeError: bad operand type for unary +: %s", typeName(val))
		}
	case *binExpr:
		switch x.op {
		case "and":
			l, err := r.eval(x.l, sc)
			if err != nil || !truthy(l) {
				return l, err
			}
			return r.eval(x.r, sc)
		case "or":
			l, err := r.eval(x.l, sc)
			if err != nil || truthy(l) {
				return l, err
			}
			return r.eval(x.r, sc)
		}
		l, err := r.eval(x.l, sc)
		if err != nil {
			return nil, err
		}
		rv, err := r.eval(x.r, sc)
		if err != nil {
			return nil, err
		}
		return binop(x.op, l, rv)
	case *compareExpr:
		left, err := r.eval(x.first, sc)
		if err != nil {
			return nil, err
		}
		for i, op := range x.ops {
			right, err := r.eval(x.rest[i], sc)
			if err != nil {
				return nil, err
			}
			ok, err := compare(op, left, right)
			if err != nil {
				return nil, err
			}
			if !ok {
				return false, nil
			}
			left = right
		}
		return true, nil
	case *condExpr:
		t, err := r.eval(x.test, sc)
		if err != nil {
			return nil, err
		}
		if truthy(t) {
			return r.eval(x.then, sc)
		}
		if x.els == nil {
			return Undefined{Hint: "the else branch of an inline if"}, nil
		}
		return r.eval(x.els, sc)
	}
	return nil, fmt.Errorf("internal: unknown expression %T", e)
}

func (r *renderer) evalArgs(args []expr, kws []kwarg, sc *scope) ([]any, *pyval.Dict, error) {
	out := make([]any, len(args))
	for i, a := range args {
		v, err := r.eval(a, sc)
		if err != nil {
			return nil, nil, err
		}
		out[i] = v
	}
	kwargs := pyval.NewDict()
	for _, kw := range kws {
		v, err := r.eval(kw.val, sc)
		if err != nil {
			return nil, nil, err
		}
		kwargs.Set(kw.name, v)
	}
	return out, kwargs, nil
}

func (r *renderer) evalSlice(x *sliceExpr, sc *scope) (any, error) {
	obj, err := r.eval(x.obj, sc)
	if err != nil {
		return nil, err
	}
	bound := func(e expr) (*int64, error) {
		if e == nil {
			return nil, nil
		}
		v, err := r.eval(e, sc)
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, nil
		}
		i, ok := asInt(v)
		if !ok {
			return nil, fmt.Errorf("TypeError: slice indices must be integers or None")
		}
		return &i, nil
	}
	start, err := bound(x.start)
	if err != nil {
		return nil, err
	}
	stop, err := bound(x.stop)
	if err != nil {
		return nil, err
	}
	step, err := bound(x.stp)
	if err != nil {
		return nil, err
	}
	if step != nil && *step != 1 {
		return nil, fmt.Errorf("unsupported: slice step other than 1")
	}
	clamp := func(p *int64, n int, def int) int {
		if p == nil {
			return def
		}
		i := int(*p)
		if i < 0 {
			i += n
			if i < 0 {
				i = 0
			}
		}
		if i > n {
			i = n
		}
		return i
	}
	switch o := obj.(type) {
	case string:
		runes := []rune(o)
		a, b := clamp(start, len(runes), 0), clamp(stop, len(runes), len(runes))
		if a >= b {
			return "", nil
		}
		return string(runes[a:b]), nil
	case Markup:
		runes := []rune(string(o))
		a, b := clamp(start, len(runes), 0), clamp(stop, len(runes), len(runes))
		if a >= b {
			return Markup(""), nil
		}
		return Markup(string(runes[a:b])), nil
	case Undefined:
		return nil, o.err()
	}
	items, ok := asList(obj)
	if !ok {
		return nil, fmt.Errorf("TypeError: %s object is not subscriptable", typeName(obj))
	}
	a, b := clamp(start, len(items), 0), clamp(stop, len(items), len(items))
	if a >= b {
		return []any{}, nil
	}
	return append([]any(nil), items[a:b]...), nil
}

// ── Attribute and item access (Environment.getattr / getitem) ────────────

func getattr(obj any, attr string) (any, error) {
	if u, ok := obj.(Undefined); ok {
		return nil, u.err()
	}
	if m := method(obj, attr); m != nil {
		return m, nil
	}
	return getitemOrUndefined(obj, attr, fmt.Sprintf("%s object has no attribute '%s'", typeName(obj), attr))
}

func getitem(obj any, key any) (any, error) {
	if u, ok := obj.(Undefined); ok {
		return nil, u.err()
	}
	if ks, ok := key.(string); ok {
		v, err := getitemOrUndefined(obj, ks, "")
		if _, undef := v.(Undefined); undef {
			if m := method(obj, ks); m != nil {
				return m, nil
			}
		}
		return v, err
	}
	if i, ok := asInt(key); ok {
		switch o := obj.(type) {
		case string:
			runes := []rune(o)
			idx := int(i)
			if idx < 0 {
				idx += len(runes)
			}
			if idx >= 0 && idx < len(runes) {
				return string(runes[idx]), nil
			}
		default:
			if items, ok := asList(obj); ok {
				idx := int(i)
				if idx < 0 {
					idx += len(items)
				}
				if idx >= 0 && idx < len(items) {
					return items[idx], nil
				}
			}
		}
	}
	return Undefined{Hint: fmt.Sprintf("%s object has no element %s", typeName(obj), pyval.Repr(key))}, nil
}

func getitemOrUndefined(obj any, key string, hint string) (any, error) {
	switch o := obj.(type) {
	case *pyval.Dict:
		if v, ok := o.Get(key); ok {
			return v, nil
		}
	case map[string]any:
		if v, ok := o[key]; ok {
			return v, nil
		}
	}
	if hint == "" {
		hint = fmt.Sprintf("%s object has no element '%s'", typeName(obj), key)
	}
	return Undefined{Hint: hint}, nil
}

// method returns a bound method for the handful of Python methods the
// templates call, or nil.
func method(obj any, name string) any {
	switch o := obj.(type) {
	case *pyval.Dict:
		switch name {
		case "items":
			return Func(func(args []any, _ *pyval.Dict) (any, error) {
				out := make([]any, 0, o.Len())
				for _, k := range o.Keys() {
					v, _ := o.Get(k)
					out = append(out, []any{k, v})
				}
				return out, nil
			})
		case "keys":
			return Func(func(args []any, _ *pyval.Dict) (any, error) {
				out := make([]any, 0, o.Len())
				for _, k := range o.Keys() {
					out = append(out, k)
				}
				return out, nil
			})
		case "values":
			return Func(func(args []any, _ *pyval.Dict) (any, error) {
				out := make([]any, 0, o.Len())
				for _, k := range o.Keys() {
					v, _ := o.Get(k)
					out = append(out, v)
				}
				return out, nil
			})
		case "get":
			return Func(func(args []any, _ *pyval.Dict) (any, error) {
				if len(args) == 0 {
					return nil, fmt.Errorf("TypeError: get expected at least 1 argument")
				}
				k, _ := args[0].(string)
				if v, ok := o.Get(k); ok {
					return v, nil
				}
				if len(args) > 1 {
					return args[1], nil
				}
				return nil, nil
			})
		}
	case map[string]any:
		return method(mapToDict(o), name)
	case string:
		return stringMethod(o, name)
	}
	return nil
}

func mapToDict(m map[string]any) *pyval.Dict {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	d := pyval.NewDict()
	for _, k := range keys {
		d.Set(k, m[k])
	}
	return d
}

func stringMethod(s string, name string) any {
	strArg := func(args []any, i int) (string, error) {
		if i >= len(args) {
			return "", fmt.Errorf("TypeError: %s() missing argument", name)
		}
		a, ok := args[i].(string)
		if !ok {
			if m, ok := args[i].(Markup); ok {
				return string(m), nil
			}
			return "", fmt.Errorf("TypeError: %s() argument must be str, not %s", name, typeName(args[i]))
		}
		return a, nil
	}
	switch name {
	case "replace":
		return Func(func(args []any, _ *pyval.Dict) (any, error) {
			old, err := strArg(args, 0)
			if err != nil {
				return nil, err
			}
			nw, err := strArg(args, 1)
			if err != nil {
				return nil, err
			}
			n := -1
			if len(args) > 2 {
				if c, ok := asInt(args[2]); ok {
					n = int(c)
				}
			}
			return strings.Replace(s, old, nw, n), nil
		})
	case "lower":
		return Func(func([]any, *pyval.Dict) (any, error) { return pyval.Lower(s), nil })
	case "upper":
		return Func(func([]any, *pyval.Dict) (any, error) { return pyval.Upper(s), nil })
	case "strip":
		return Func(func([]any, *pyval.Dict) (any, error) { return strings.TrimSpace(s), nil })
	case "startswith":
		return Func(func(args []any, _ *pyval.Dict) (any, error) {
			p, err := strArg(args, 0)
			return strings.HasPrefix(s, p), err
		})
	case "endswith":
		return Func(func(args []any, _ *pyval.Dict) (any, error) {
			p, err := strArg(args, 0)
			return strings.HasSuffix(s, p), err
		})
	case "split":
		return Func(func(args []any, _ *pyval.Dict) (any, error) {
			var parts []string
			if len(args) == 0 || args[0] == nil {
				parts = strings.Fields(s)
			} else {
				sep, err := strArg(args, 0)
				if err != nil {
					return nil, err
				}
				parts = strings.Split(s, sep)
			}
			out := make([]any, len(parts))
			for i, p := range parts {
				out[i] = p
			}
			return out, nil
		})
	}
	return nil
}

// ── Python semantics helpers ─────────────────────────────────────────────

func truthy(v any) bool {
	switch x := v.(type) {
	case Undefined:
		return false
	case Markup:
		return x != ""
	}
	return pyval.Truthy(v)
}

func asInt(v any) (int64, bool) {
	if b, ok := v.(bool); ok {
		if b {
			return 1, true
		}
		return 0, true
	}
	return pyval.AsInt(v)
}

// asNumber returns a numeric value as float64 plus whether it was numeric;
// bool counts, as it does in Python arithmetic.
func asNumber(v any) (float64, bool) {
	switch v.(type) {
	case nil, string, Markup, Undefined:
		return 0, false
	}
	return pyval.AsFloat(v)
}

func isFloat(v any) bool {
	_, ok := v.(float64)
	return ok
}

func asList(v any) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out, true
	}
	return nil, false
}

// iterate is Python's iter() over the value model.
func iterate(v any) ([]any, error) {
	switch x := v.(type) {
	case Undefined:
		return nil, nil
	case *pyval.Dict:
		out := make([]any, 0, x.Len())
		for _, k := range x.Keys() {
			out = append(out, k)
		}
		return out, nil
	case map[string]any:
		return iterate(mapToDict(x))
	case string:
		out := make([]any, 0, utf8.RuneCountInString(x))
		for _, r := range x {
			out = append(out, string(r))
		}
		return out, nil
	}
	if items, ok := asList(v); ok {
		return items, nil
	}
	return nil, fmt.Errorf("TypeError: %s object is not iterable", typeName(v))
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "'NoneType'"
	case bool:
		return "'bool'"
	case string, Markup:
		return "'str'"
	case float64:
		return "'float'"
	case []any, []string:
		return "'list'"
	case *pyval.Dict, map[string]any:
		return "'dict'"
	case Undefined:
		return "'Undefined'"
	case Func:
		return "'function'"
	}
	if _, ok := pyval.AsInt(v); ok {
		return "'int'"
	}
	return fmt.Sprintf("'%T'", v)
}

func binop(op string, l, r any) (any, error) {
	if u, ok := l.(Undefined); ok && op != "~" {
		return nil, u.err()
	}
	if u, ok := r.(Undefined); ok && op != "~" {
		return nil, u.err()
	}
	if op == "~" {
		return pyval.Str(l) + pyval.Str(r), nil
	}
	// sequences
	if op == "+" {
		ls, lok := stringOf(l)
		rs, rok := stringOf(r)
		if lok && rok {
			_, lm := l.(Markup)
			_, rm := r.(Markup)
			switch {
			case lm && !rm:
				return Markup(ls + Escape(rs)), nil
			case rm && !lm:
				return Markup(Escape(ls) + rs), nil
			case lm && rm:
				return Markup(ls + rs), nil
			}
			return ls + rs, nil
		}
		if la, ok := asList(l); ok {
			if ra, ok := asList(r); ok {
				return append(append([]any{}, la...), ra...), nil
			}
		}
	}
	if op == "%" {
		if ls, ok := stringOf(l); ok {
			args, isList := asList(r)
			if !isList {
				args = []any{r}
			}
			return pyval.PercentFormat(ls, args)
		}
	}
	lf, lok := asNumber(l)
	rf, rok := asNumber(r)
	if !lok || !rok {
		return nil, fmt.Errorf("TypeError: unsupported operand type(s) for %s: %s and %s", op, typeName(l), typeName(r))
	}
	li, lInt := asInt(l)
	ri, rInt := asInt(r)
	bothInt := lInt && rInt && !isFloat(l) && !isFloat(r)
	switch op {
	case "+":
		if bothInt {
			return li + ri, nil
		}
		return lf + rf, nil
	case "-":
		if bothInt {
			return li - ri, nil
		}
		return lf - rf, nil
	case "*":
		if bothInt {
			return li * ri, nil
		}
		return lf * rf, nil
	case "/":
		if rf == 0 {
			return nil, fmt.Errorf("ZeroDivisionError: division by zero")
		}
		return lf / rf, nil
	case "//":
		if rf == 0 {
			return nil, fmt.Errorf("ZeroDivisionError: integer division or modulo by zero")
		}
		if bothInt {
			q := li / ri
			if (li%ri != 0) && ((li < 0) != (ri < 0)) {
				q--
			}
			return q, nil
		}
		return math.Floor(lf / rf), nil
	case "%":
		if rf == 0 {
			return nil, fmt.Errorf("ZeroDivisionError: integer division or modulo by zero")
		}
		if bothInt {
			m := li % ri
			if m != 0 && ((m < 0) != (ri < 0)) {
				m += ri
			}
			return m, nil
		}
		m := math.Mod(lf, rf)
		if m != 0 && ((m < 0) != (rf < 0)) {
			m += rf
		}
		return m, nil
	case "**":
		if bothInt && ri >= 0 {
			res := int64(1)
			for i := int64(0); i < ri; i++ {
				res *= li
			}
			return res, nil
		}
		return math.Pow(lf, rf), nil
	}
	return nil, fmt.Errorf("internal: unknown operator %s", op)
}

func stringOf(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case Markup:
		return string(x), true
	}
	return "", false
}

func equal(l, r any) bool {
	_, lu := l.(Undefined)
	_, ru := r.(Undefined)
	if lu || ru {
		return lu && ru
	}
	if l == nil || r == nil {
		return l == nil && r == nil
	}
	if ls, ok := stringOf(l); ok {
		rs, ok := stringOf(r)
		return ok && ls == rs
	}
	if lf, ok := asNumber(l); ok {
		rf, ok := asNumber(r)
		return ok && lf == rf
	}
	if la, ok := asList(l); ok {
		ra, ok := asList(r)
		if !ok || len(la) != len(ra) {
			return false
		}
		for i := range la {
			if !equal(la[i], ra[i]) {
				return false
			}
		}
		return true
	}
	if ld, ok := l.(*pyval.Dict); ok {
		rd, ok := r.(*pyval.Dict)
		if !ok || ld.Len() != rd.Len() {
			return false
		}
		for _, k := range ld.Keys() {
			lv, _ := ld.Get(k)
			rv, ok := rd.Get(k)
			if !ok || !equal(lv, rv) {
				return false
			}
		}
		return true
	}
	return false
}

func compare(op string, l, r any) (bool, error) {
	switch op {
	case "==":
		return equal(l, r), nil
	case "!=":
		return !equal(l, r), nil
	case "in", "notin":
		in, err := contains(r, l)
		if err != nil {
			return false, err
		}
		return in == (op == "in"), nil
	}
	if u, ok := l.(Undefined); ok {
		return false, u.err()
	}
	if u, ok := r.(Undefined); ok {
		return false, u.err()
	}
	var c int
	if ls, ok := stringOf(l); ok {
		rs, ok := stringOf(r)
		if !ok {
			return false, orderErr(op, l, r)
		}
		c = strings.Compare(ls, rs)
	} else if lf, ok := asNumber(l); ok {
		rf, ok := asNumber(r)
		if !ok {
			return false, orderErr(op, l, r)
		}
		switch {
		case lf < rf:
			c = -1
		case lf > rf:
			c = 1
		}
	} else {
		return false, orderErr(op, l, r)
	}
	switch op {
	case "<":
		return c < 0, nil
	case "<=":
		return c <= 0, nil
	case ">":
		return c > 0, nil
	default:
		return c >= 0, nil
	}
}

func orderErr(op string, l, r any) error {
	return fmt.Errorf("TypeError: '%s' not supported between instances of %s and %s", op, typeName(l), typeName(r))
}

func contains(container, item any) (bool, error) {
	switch c := container.(type) {
	case Undefined:
		return false, nil
	case string, Markup:
		cs, _ := stringOf(c)
		is, ok := stringOf(item)
		if !ok {
			return false, fmt.Errorf("TypeError: 'in <string>' requires string as left operand, not %s", typeName(item))
		}
		return strings.Contains(cs, is), nil
	case *pyval.Dict:
		k, ok := item.(string)
		if !ok {
			return false, nil
		}
		_, has := c.Get(k)
		return has, nil
	case map[string]any:
		k, ok := item.(string)
		if !ok {
			return false, nil
		}
		_, has := c[k]
		return has, nil
	}
	if items, ok := asList(container); ok {
		for _, it := range items {
			if equal(it, item) {
				return true, nil
			}
		}
		return false, nil
	}
	return false, fmt.Errorf("TypeError: argument of type %s is not iterable", typeName(container))
}
