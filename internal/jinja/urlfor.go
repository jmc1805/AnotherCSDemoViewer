package jinja

import (
	"fmt"
	"strings"

	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

// Route describes one Flask endpoint for URLFor by its rule.
type Route struct {
	Rule string // Flask rule syntax: "/players/<path:name>"
}

// URLFor returns a url_for global over the given endpoint table, matching
// Flask/werkzeug's URL building for the rules this app uses: a rule
// variable is quoted with werkzeug's path-segment safe set, and any keyword
// the rule does not consume becomes a query argument in the order given.
func URLFor(endpoints map[string]Route) Func {
	return func(args []any, kwargs *pyval.Dict) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("TypeError: url_for() takes one positional argument")
		}
		endpoint := pyval.Str(args[0])
		rule, ok := endpoints[endpoint]
		if !ok {
			return nil, fmt.Errorf("BuildError: could not build url for endpoint %q", endpoint)
		}
		used := map[string]bool{}
		var b strings.Builder
		r := rule.Rule
		for {
			i := strings.IndexByte(r, '<')
			if i < 0 {
				b.WriteString(r)
				break
			}
			b.WriteString(r[:i])
			j := strings.IndexByte(r[i:], '>')
			if j < 0 {
				return nil, fmt.Errorf("bad rule %q", rule.Rule)
			}
			spec := r[i+1 : i+j]
			name := spec
			if k := strings.IndexByte(spec, ':'); k >= 0 {
				name = spec[k+1:]
			}
			v, ok := kwargs.Get(name)
			if !ok {
				return nil, fmt.Errorf("BuildError: missing value for %q building %q", name, endpoint)
			}
			used[name] = true
			b.WriteString(urlQuote(pyval.Str(v), "!$&'()*+,/:;=@"))
			r = r[i+j+1:]
		}
		var query []string
		for _, k := range kwargs.Keys() {
			if used[k] {
				continue
			}
			v, _ := kwargs.Get(k)
			if v == nil {
				continue
			}
			query = append(query, urlQuote(k, "!$'()*,/:;?@")+"="+
				strings.ReplaceAll(urlQuote(pyval.Str(v), "!$'()*,/:;?@ "), " ", "+"))
		}
		if len(query) > 0 {
			b.WriteString("?" + strings.Join(query, "&"))
		}
		return b.String(), nil
	}
}
