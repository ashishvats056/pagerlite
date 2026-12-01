package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/template"
)

// expr is one compiled value expression. The syntax is documented at the
// top of mapper.go. It is either a text/template or a list of fallback
// terms of which the first non-empty one wins.
type expr struct {
	field string // mapping key it came from, used in error messages
	terms []term
	tmpl  *template.Template
}

// term is one alternative of an expression: a quoted literal or a path.
type term struct {
	isLiteral bool
	literal   string
	fromRoot  bool     // path started with "^": read from the whole body
	path      []string // empty means the item (or body) itself
}

// templateFuncs are the helpers available inside {{ }} expressions.
var templateFuncs = template.FuncMap{
	"lower":   func(v any) string { return strings.ToLower(stringify(v)) },
	"upper":   func(v any) string { return strings.ToUpper(stringify(v)) },
	"default": func(def, v any) any { return pick(isEmpty(v), def, v) },
	"get":     func(v any, path string) any { return lookup(v, strings.Split(path, ".")) },
}

func pick(cond bool, a, b any) any {
	if cond {
		return a
	}
	return b
}

// compileExpr parses src once at Build time. An empty src gives a nil
// expression, which always evaluates to "".
func compileExpr(field, src string) (*expr, error) {
	src = strings.TrimSpace(src)
	if src == "" {
		return nil, nil
	}
	if strings.Contains(src, "{{") {
		t, err := template.New(field).Option("missingkey=zero").Funcs(templateFuncs).Parse(src)
		if err != nil {
			return nil, fmt.Errorf("mapping %s: invalid template: %w", field, err)
		}
		return &expr{field: field, tmpl: t}, nil
	}
	parts, err := splitAlternatives(src)
	if err != nil {
		return nil, fmt.Errorf("mapping %s: %w", field, err)
	}
	e := &expr{field: field}
	for _, p := range parts {
		t, err := parseTerm(p)
		if err != nil {
			return nil, fmt.Errorf("mapping %s: %w", field, err)
		}
		e.terms = append(e.terms, t)
	}
	return e, nil
}

// compilePath compiles an expression that must be a plain path (items,
// labels_from): no literals, no templates, no fallbacks.
func compilePath(field, src string) (*expr, error) {
	e, err := compileExpr(field, src)
	if err != nil || e == nil {
		return e, err
	}
	if e.tmpl != nil || len(e.terms) != 1 || e.terms[0].isLiteral {
		return nil, fmt.Errorf("mapping %s: must be a plain dotted path", field)
	}
	return e, nil
}

// splitAlternatives splits on "|" outside single quotes.
func splitAlternatives(src string) ([]string, error) {
	var parts []string
	var cur strings.Builder
	inQuote := false
	for _, r := range src {
		switch {
		case r == '\'':
			inQuote = !inQuote
			cur.WriteRune(r)
		case r == '|' && !inQuote:
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if inQuote {
		return nil, errors.New("unterminated quoted literal")
	}
	return append(parts, cur.String()), nil
}

func parseTerm(p string) (term, error) {
	p = strings.TrimSpace(p)
	switch {
	case p == "":
		return term{}, errors.New("empty alternative in expression")
	case strings.HasPrefix(p, "'"):
		if len(p) < 2 || !strings.HasSuffix(p, "'") || strings.Count(p, "'") != 2 {
			return term{}, errors.New("quoted literal must be a single '...' alternative")
		}
		return term{isLiteral: true, literal: p[1 : len(p)-1]}, nil
	case strings.Contains(p, "'"):
		return term{}, errors.New("stray quote in path")
	case p == "$":
		return term{}, nil
	case p == "^":
		return term{fromRoot: true}, nil
	}
	t := term{}
	if strings.HasPrefix(p, "^.") {
		t.fromRoot = true
		p = p[2:]
	}
	t.path = strings.Split(p, ".")
	for _, seg := range t.path {
		if seg == "" {
			return term{}, errors.New("empty segment in path")
		}
	}
	return t, nil
}

// raw returns the first non-empty value of the expression (nil if none).
// Template results are always strings; a template that fails at run time
// (for example walking through a missing object) yields "".
func (e *expr) raw(item, root any) any {
	if e == nil {
		return nil
	}
	if e.tmpl != nil {
		var b strings.Builder
		data := map[string]any{"item": item, "root": root}
		if err := e.tmpl.Execute(&b, data); err != nil {
			return nil
		}
		return strings.ReplaceAll(b.String(), "<no value>", "")
	}
	for _, t := range e.terms {
		v := t.eval(item, root)
		if !isEmpty(v) {
			return v
		}
	}
	return nil
}

func (t term) eval(item, root any) any {
	if t.isLiteral {
		return t.literal
	}
	base := item
	if t.fromRoot {
		base = root
	}
	return lookup(base, t.path)
}

// text evaluates the expression to a string. With scalarOnly, an object or
// array result is an error (used for title).
func (e *expr) text(item, root any, scalarOnly bool) (string, error) {
	v := e.raw(item, root)
	if scalarOnly {
		switch v.(type) {
		case map[string]any, []any:
			return "", fmt.Errorf("mapping %s: value is an object or array, not text", e.field)
		}
	}
	return stringify(v), nil
}

// lookup walks a dotted path; numeric segments index arrays. Anything
// missing yields nil.
func lookup(v any, path []string) any {
	for _, seg := range path {
		switch c := v.(type) {
		case map[string]any:
			v = c[seg]
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(c) {
				return nil
			}
			v = c[i]
		default:
			return nil
		}
	}
	return v
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case map[string]any:
		return len(x) == 0
	case []any:
		return len(x) == 0
	}
	return false
}

// stringify renders a decoded JSON value as text; objects and arrays
// become compact JSON.
func stringify(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case map[string]any, []any:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	}
	return fmt.Sprint(v)
}
