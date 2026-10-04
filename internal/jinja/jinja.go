// Package jinja renders this repo's Jinja2 templates (templates/*.html)
// from Go, per GO_MIGRATION.md's Phase 4, so the Go server can serve the
// exact same template files the Flask server does.
//
// WHY NOT html/template (the design departure this phase records):
// GO_MIGRATION.md §3.2 planned to mirror each template in html/template,
// but §7 also states that every file under templates/ stays byte-identical
// and unmodified. Both cannot hold - html/template cannot read `{% extends
// %}`, `{{ x|tojson }}` or `'%.1f'|format(v)` - and keeping a second copy
// of 7,600 lines of templates in another syntax would give every future
// template edit two places to land during the coexistence window. So this
// package implements the subset of Jinja the templates actually use, with
// Python semantics, and the templates stay the single source of truth.
//
// The supported subset (everything grep finds in templates/, plus the
// obvious neighbours):
//
//	statements  extends, block, if/elif/else, for (tuple unpacking, loop.*,
//	            for-else), set
//	expressions literals (str, int, float, list, tuple, dict, true/false/
//	            none), attribute/item access, slices, calls, filters,
//	            `is [not] none|defined|undefined`, and/or/not, comparisons
//	            incl. `in`/`not in`, + - * / // % ** ~, conditional
//	            expressions with an optional else
//	filters     length count lower upper capitalize join format urlencode
//	            tojson default d e escape safe string int float round abs
//	            first last list trim replace title, plus any the caller
//	            registers (the web layer adds map_label)
//	methods     dict.items/keys/values/get, str.replace/lower/upper/strip/
//	            startswith/endswith/split
//
// Semantics follow Flask's environment: autoescape on, markupsafe's
// escaping (&<>"' -> &amp; &lt; &gt; &#34; &#39;), the default Undefined
// (renders empty, is falsy, iterates empty, has length 0, and raises on
// attribute access, arithmetic, ordering and numeric formatting), Python
// truthiness, int/float distinction, str()/repr() of floats, and `tojson`
// written by Flask's JSON provider. Anything outside the subset is a parse
// error at load time rather than a silently different render.
package jinja

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// Markup is a string that must not be escaped again (markupsafe.Markup).
type Markup string

// PyStr implements pyval.PyStringer.
func (m Markup) PyStr() string { return string(m) }

// Undefined is Jinja's default Undefined: a missing variable/attribute.
type Undefined struct{ Hint string }

// PyStr implements pyval.PyStringer - str(Undefined) is "".
func (Undefined) PyStr() string { return "" }

func (u Undefined) err() error {
	if u.Hint == "" {
		return fmt.Errorf("UndefinedError: value is undefined")
	}
	return fmt.Errorf("UndefinedError: %s is undefined", u.Hint)
}

// Func is a global callable (url_for) or a bound method.
type Func func(args []any, kwargs *pyval.Dict) (any, error)

// Filter is a template filter: value | name(args, kwargs).
type Filter func(value any, args []any, kwargs *pyval.Dict) (any, error)

// Environment loads templates from a directory and renders them.
type Environment struct {
	Dir     string
	Filters map[string]Filter
	Globals map[string]any

	mu    sync.Mutex
	cache map[string]*template
}

type template struct {
	name string
	body []node
}

// New creates an Environment over dir with the built-in filters.
func New(dir string) *Environment {
	return &Environment{Dir: dir, Filters: builtinFilters(), Globals: map[string]any{}}
}

func (e *Environment) load(name string) (*template, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t, ok := e.cache[name]; ok {
		return t, nil
	}
	clean := filepath.Clean(filepath.FromSlash(name))
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return nil, fmt.Errorf("TemplateNotFound: %s", name)
	}
	src, err := os.ReadFile(filepath.Join(e.Dir, clean))
	if err != nil {
		return nil, fmt.Errorf("TemplateNotFound: %s", name)
	}
	pieces, err := lexTemplate(name, string(src))
	if err != nil {
		return nil, err
	}
	body, err := parseTemplate(name, pieces)
	if err != nil {
		return nil, err
	}
	t := &template{name: name, body: body}
	if e.cache == nil {
		e.cache = map[string]*template{}
	}
	e.cache[name] = t
	return t, nil
}

// Check parses every named template, so a template outside the supported
// subset fails at startup rather than on its first request.
func (e *Environment) Check(names ...string) error {
	for _, n := range names {
		if _, err := e.load(n); err != nil {
			return err
		}
	}
	return nil
}

// Render renders a template with the given context variables.
func (e *Environment) Render(name string, ctx map[string]any) (string, error) {
	t, err := e.load(name)
	if err != nil {
		return "", err
	}
	r := &renderer{env: e, ctx: ctx, blocks: map[string][]node{}}
	var out strings.Builder
	// Walk the extends chain, most-derived template first. A child's own
	// output outside blocks is discarded once it extends a parent, as
	// Jinja's generated code does.
	for {
		parentName := ""
		top := &scope{vars: map[string]any{}}
		var discard strings.Builder
		for _, n := range t.body {
			if b, ok := n.(*blockNode); ok {
				if _, seen := r.blocks[b.name]; !seen {
					r.blocks[b.name] = b.body
				}
			}
		}
		extends := false
		for _, n := range t.body {
			if ex, ok := n.(*extendsNode); ok {
				v, err := r.eval(ex.parent, top)
				if err != nil {
					return "", err
				}
				parentName = pyval.Str(v)
				extends = true
				break
			}
		}
		if !extends {
			if err := r.renderNodes(&out, t.body, top); err != nil {
				return "", err
			}
			return out.String(), nil
		}
		// Statements before/around extends still execute (e.g. set), but
		// their output is dropped.
		if err := r.renderNodes(&discard, withoutBlocks(t.body), top); err != nil {
			return "", err
		}
		t, err = e.load(parentName)
		if err != nil {
			return "", err
		}
	}
}

func withoutBlocks(body []node) []node {
	out := make([]node, 0, len(body))
	for _, n := range body {
		switch n.(type) {
		case *blockNode, *extendsNode:
			continue
		}
		out = append(out, n)
	}
	return out
}

// ── Rendering ────────────────────────────────────────────────────────────

type scope struct {
	vars   map[string]any
	parent *scope
}

func (s *scope) lookup(name string) (any, bool) {
	for c := s; c != nil; c = c.parent {
		if v, ok := c.vars[name]; ok {
			return v, true
		}
	}
	return nil, false
}

type renderer struct {
	env    *Environment
	ctx    map[string]any
	blocks map[string][]node
}

func (r *renderer) renderNodes(out *strings.Builder, body []node, sc *scope) error {
	for _, n := range body {
		if err := r.renderNode(out, n, sc); err != nil {
			return err
		}
	}
	return nil
}

func (r *renderer) renderNode(out *strings.Builder, n node, sc *scope) error {
	switch x := n.(type) {
	case *textNode:
		out.WriteString(x.text)
	case *outputNode:
		v, err := r.eval(x.expr, sc)
		if err != nil {
			return err
		}
		out.WriteString(toOutput(v))
	case *ifNode:
		for _, br := range x.branches {
			v, err := r.eval(br.cond, sc)
			if err != nil {
				return err
			}
			if truthy(v) {
				return r.renderNodes(out, br.body, sc)
			}
		}
		return r.renderNodes(out, x.elseBody, sc)
	case *forNode:
		return r.renderFor(out, x, sc)
	case *setNode:
		v, err := r.eval(x.val, sc)
		if err != nil {
			return err
		}
		sc.vars[x.name] = v
	case *blockNode:
		body := r.blocks[x.name]
		if body == nil {
			body = x.body
		}
		// A block renders against the template context, not the caller's
		// local scope.
		return r.renderNodes(out, body, &scope{vars: map[string]any{}})
	case *extendsNode:
		// handled by Render
	}
	return nil
}

func (r *renderer) renderFor(out *strings.Builder, f *forNode, sc *scope) error {
	iterVal, err := r.eval(f.iter, sc)
	if err != nil {
		return err
	}
	items, err := iterate(iterVal)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return r.renderNodes(out, f.elseBody, sc)
	}
	for i, item := range items {
		inner := &scope{vars: map[string]any{}, parent: sc}
		if len(f.targets) == 1 {
			inner.vars[f.targets[0]] = item
		} else {
			parts, err := iterate(item)
			if err != nil {
				return err
			}
			if len(parts) != len(f.targets) {
				return fmt.Errorf("ValueError: cannot unpack %d values into %d targets", len(parts), len(f.targets))
			}
			for j, t := range f.targets {
				inner.vars[t] = parts[j]
			}
		}
		n := int64(len(items))
		inner.vars["loop"] = pyval.NewDict(
			"index", int64(i+1), "index0", int64(i),
			"revindex", n-int64(i), "revindex0", n-int64(i)-1,
			"first", i == 0, "last", i == len(items)-1, "length", n,
		)
		if err := r.renderNodes(out, f.body, inner); err != nil {
			return err
		}
	}
	return nil
}

// toOutput is what `{{ v }}` writes: Undefined -> "", Markup verbatim,
// everything else str() and escaped.
func toOutput(v any) string {
	switch x := v.(type) {
	case Undefined:
		return ""
	case Markup:
		return string(x)
	}
	return Escape(pyval.Str(v))
}

// Escape is markupsafe.escape for a plain string.
func Escape(s string) string {
	if !strings.ContainsAny(s, "&<>\"'") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&#34;")
		case '\'':
			b.WriteString("&#39;")
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
