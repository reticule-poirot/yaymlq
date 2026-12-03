// Package pathexpr parses yaymlq path expressions into an ordered list of segments.
//
// It is shared by the query engine (internal/query) and the editor
// (internal/ymledit) so both understand exactly the same syntax.
package pathexpr

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SyntaxError marks a Parse failure as being about the path expression's own
// syntax (an unterminated bracket or quote, a bad index, invalid UTF-8) —
// distinct from a failure to resolve that path against data, which Parse
// never produces. Callers use errors.As to tell the two apart, e.g. to map a
// bad expression to a usage-class exit code.
type SyntaxError struct{ err error }

func (e *SyntaxError) Error() string { return e.err.Error() }
func (e *SyntaxError) Unwrap() error { return e.err }

func syntaxErrorf(format string, args ...any) error {
	return &SyntaxError{fmt.Errorf(format, args...)}
}

// KeyText is a decoded mapping key's string form: the spelling a path
// expression uses to address it, which is what a key list offers, what a
// segment is matched against, and what a renderer that needs string keys must
// use. Only nil needs saying: fmt.Sprint renders it "<nil>", which named a key
// no expression could resolve, so a document with a null key advertised one
// spelling and answered to another (#203). YAML spells that key `null`.
//
// It lives here because both halves need the same answer and share no
// resolution code: JSON object member names have to be strings, and a member
// name that isn't the path spelling can't be read back as a path (#239).
func KeyText(k any) string {
	if k == nil {
		return "null"
	}
	return fmt.Sprint(k)
}

// Segment is a single step in a parsed path: a map key, a slice index, a
// wildcard that fans out over every child of a mapping or list, or a
// recursive descent that fans out over every node at every depth.
type Segment struct {
	Key        string
	Index      int
	IsIndex    bool
	IsWildcard bool
	IsDescend  bool
}

// Fans reports whether the segment matches more than one node: a wildcard
// over one level, or a recursive descent over every level. The editing verbs
// refuse both for the same reason — an edit has to name one place, and a path
// that fans out names none — so they test this rather than each kind
// separately, which is what stops a new fan-out kind being accepted by
// default.
//
// apply's ops take literal paths too, so --paths is the only route from a
// fan-out query to an edit, and a path it emits must resolve. Across a stream
// that route needs -o json: a bare path repeats per document and only that form
// carries the index (#159).
func (s Segment) Fans() bool { return s.IsWildcard || s.IsDescend }

// String renders a single segment.
func (s Segment) String() string {
	switch {
	case s.IsDescend:
		return "**"
	case s.IsWildcard:
		return "*"
	case s.IsIndex:
		return fmt.Sprintf("[%d]", s.Index)
	default:
		return s.Key
	}
}

// Format renders a segment trail as a path expression like `a.b[0].c`.
//
// The output is meant to be fed back to Parse — that round trip is what
// `get --paths` exists for — so a key whose literal text would parse as
// something else is quoted (see quoteKey). Segment.String is the
// unquoted display form and stays as it is.
func Format(segs []Segment) string {
	var b []byte
	for _, s := range segs {
		if s.IsIndex {
			b = append(b, s.String()...)
			continue
		}
		if len(b) > 0 {
			b = append(b, '.')
		}
		if s.IsWildcard || s.IsDescend {
			b = append(b, s.String()...)
			continue
		}
		b = append(b, quoteKey(s.Key)...)
	}
	if len(b) == 0 {
		return "."
	}
	return string(b)
}

// quoteKey renders a map key as path-expression text, wrapping it in quotes
// when its bare form would parse as something other than that key: a `.` or
// `[` splits it across segments, a lone `*` becomes a wildcard, a lone `**`
// becomes a recursive descent, an integer becomes an index, and an empty key
// disappears entirely. Either quote
// character inside the key also forces quoting, since Parse treats one as
// the start of a quoted run.
//
// Whitespace and "=" are quoted too, and those rules are about the
// consumers rather than about Parse, which cares about neither: a rendered
// path is read a line and a word at a time, and an apply script splits an
// op on its first unquoted "=", so an unquoted key holding either was
// silently cut in half downstream and the edit landed on a key that didn't
// exist (#158). cmd's FuzzPathThroughEditScript is what keeps this list
// honest, since it checks a rendered path against the script grammar
// directly rather than against a guess about it.
//
// Every key round-trips: a newline, a backslash, or both quote characters at
// once are escaped (see unescape), so there is no key Format cannot render
// on one line and Parse cannot read back.
func quoteKey(key string) string {
	if !needsQuoting(key) {
		return key
	}
	// With only one of the two quote characters in the key, the other one
	// does the quoting and nothing needs escaping — which reads better, and
	// is what this produced before escapes existed. A key holding both is
	// what escapes are for.
	q := byte('"')
	if strings.ContainsRune(key, '"') && !strings.ContainsRune(key, '\'') {
		q = '\''
	}
	var b strings.Builder
	b.WriteByte(q)
	for i := 0; i < len(key); i++ {
		switch c := key[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case q:
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte(q)
	return b.String()
}

func needsQuoting(key string) bool {
	if key == "" || key == "*" || key == "**" {
		return true
	}
	if strings.ContainsRune(key, '=') || strings.ContainsFunc(key, unicode.IsSpace) {
		return true
	}
	// A backslash is only an escape inside quotes, so an unquoted one is
	// already literal — but quoting it (and escaping it) is what keeps
	// Format's output readable back as the same key regardless of which
	// side of a quote it lands on.
	if strings.ContainsRune(key, '\\') {
		return true
	}
	// Also a consumer rule, not a Parse one: an apply op may begin with a
	// flag (--doc N), so a key spelled like one has to arrive quoted or the
	// script grammar takes it for the flag.
	if strings.HasPrefix(key, "--") {
		return true
	}
	if strings.ContainsAny(key, `.["'`) {
		return true
	}
	_, err := strconv.Atoi(key)
	return err == nil
}

// unescape maps the character after a backslash inside a quoted segment to
// the byte it stands for. An unrecognised one is rejected rather than read
// as itself: silently dropping the backslash would turn a typo into a path
// that resolves somewhere else, and refusing leaves room to add escapes
// later without changing what an existing path means.
func unescape(c byte) (byte, bool) {
	switch c {
	case '\\', '"', '\'':
		return c, true
	case 'n':
		return '\n', true
	case 't':
		return '\t', true
	case 'r':
		return '\r', true
	}
	return 0, false
}

// Parse turns a path expression into an ordered list of segments.
//
// Supported syntax:
//
//	.a.b.c      map keys, leading dot optional
//	a.b.c       same as above
//	a[0].b      bracketed slice index
//	a.0.b       bare numeric segment is treated as a slice index
//	a.*.b       wildcard: every value of a mapping or list
//	a[].b       wildcard, jq-style
//	a[*].b      wildcard
//	**.b        recursive descent: `b` at any depth, this level included
//	a.**.b      same, anywhere under `a`
//	a.**        `a` and every node beneath it
//	"a.b".c     quoted segment containing a literal dot (never a wildcard/index)
//	"a\nb"      inside quotes, \\ escapes: \\ \" \' \n \t \r
//	            (outside quotes a backslash is an ordinary character)
//
// An empty path (or ".") returns no segments, which callers treat as "the whole
// document".
func Parse(expr string) ([]Segment, error) {
	if !utf8.ValidString(expr) {
		return nil, syntaxErrorf("path %q is not valid UTF-8", expr)
	}
	expr = strings.TrimSpace(expr)
	expr = strings.TrimPrefix(expr, ".")
	if expr == "" {
		return nil, nil
	}

	p := parser{expr: expr}
	for p.i < len(expr) {
		var err error
		switch c := expr[p.i]; c {
		case '.':
			p.flush()
			p.i++
		case '[':
			p.flush()
			err = p.bracket()
		case '"', '\'':
			err = p.quotedRun(c)
		default:
			p.buf.WriteByte(c)
			p.i++
		}
		if err != nil {
			return nil, err
		}
	}
	p.flush()
	return p.segs, nil
}

// parser is Parse's state while scanning expr left to right. A segment's
// text builds up in buf until a '.' or '[' (or the end) ends it, and quoted
// marks a token that had a quoted part, which makes it a key whatever it
// spells: `"*"` is a key named *, and `""` an empty key.
type parser struct {
	expr   string
	i      int
	segs   []Segment
	buf    strings.Builder
	quoted bool
}

// flush turns the token built up in buf, if any, into a segment.
func (p *parser) flush() {
	if p.buf.Len() == 0 && !p.quoted {
		return
	}
	tok := p.buf.String()
	p.buf.Reset()
	wasQuoted := p.quoted
	p.quoted = false

	switch {
	case wasQuoted:
		p.segs = append(p.segs, Segment{Key: tok})
	case tok == "*":
		p.segs = append(p.segs, Segment{IsWildcard: true})
	case tok == "**":
		p.segs = append(p.segs, Segment{IsDescend: true})
	default:
		if n, err := strconv.Atoi(tok); err == nil {
			p.segs = append(p.segs, Segment{Index: n, IsIndex: true})
			return
		}
		p.segs = append(p.segs, Segment{Key: tok})
	}
}

// bracket reads a `[...]` starting at p.i: a wildcard or an index. A '.'
// right after the ']' is consumed too, so `a[0].b` and `a[0]b` read alike.
func (p *parser) bracket() error {
	end := strings.IndexByte(p.expr[p.i:], ']')
	if end < 0 {
		return syntaxErrorf("unterminated '[' in path %q", p.expr)
	}
	inner := strings.TrimSpace(p.expr[p.i+1 : p.i+end])
	switch inner {
	case "", "*":
		p.segs = append(p.segs, Segment{IsWildcard: true})
	default:
		n, err := strconv.Atoi(inner)
		if err != nil {
			return syntaxErrorf("invalid array index %q in path %q", inner, p.expr)
		}
		p.segs = append(p.segs, Segment{Index: n, IsIndex: true})
	}
	p.i += end + 1
	if p.i < len(p.expr) && p.expr[p.i] == '.' {
		p.i++
	}
	return nil
}

// quotedRun reads a quoted run starting at p.i (the opening quote) into buf,
// resolving escapes. It does not end the token: text right after the
// closing quote joins the same segment.
func (p *parser) quotedRun(quote byte) error {
	p.quoted = true
	p.i++
	for p.i < len(p.expr) && p.expr[p.i] != quote {
		if p.expr[p.i] != '\\' {
			p.buf.WriteByte(p.expr[p.i])
			p.i++
			continue
		}
		if p.i+1 >= len(p.expr) {
			return syntaxErrorf("path %q ends with a trailing backslash", p.expr)
		}
		lit, ok := unescape(p.expr[p.i+1])
		if !ok {
			return syntaxErrorf(`unknown escape "\%c" in path %q (want \\ \" \' \n \t \r)`, p.expr[p.i+1], p.expr)
		}
		p.buf.WriteByte(lit)
		p.i += 2
	}
	if p.i >= len(p.expr) {
		return syntaxErrorf("unterminated %c-quote in path %q", quote, p.expr)
	}
	p.i++
	return nil
}
