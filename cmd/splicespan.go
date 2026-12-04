package cmd

import (
	"bytes"
	"strings"

	"go.yaml.in/yaml/v4"
)

// renderScalar is the encoder's spelling of n alone, on one line and without
// its comments.
func renderScalar(n *yaml.Node, key bool) (string, error) {
	c := *n
	c.HeadComment, c.LineComment, c.FootComment = "", "", ""
	c.Line, c.Column = 0, 0
	if c.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		c.Style = 0
	}
	b, err := marshalNode(&c)
	if err != nil {
		return "", decline("render: %v", err)
	}
	text := strings.TrimSuffix(string(b), "\n")
	if strings.ContainsAny(text, "\n\r") {
		return "", decline("a rendering over more than one line")
	}
	// The encoder writes a key longer than this in explicit "? " form, which
	// one span in the key's place cannot hold.
	if key && len(text) > 1000 {
		return "", decline("a key too long for implicit form")
	}
	return text, nil
}

// skipProperties advances p past any "&anchor"/"!tag" properties at the head
// of a node's span — scalarSpan's and flowSpan's shared prefix, since both a
// scalar and a flow collection can carry either, in either order, each
// followed by its own run of blank space. A verbatim tag ("!<...>") is
// walked to its '>' first, though the generic non-blank skip that follows
// would land in the same place: a tag URI has no literal space to stop on
// early.
func skipProperties(src []byte, p, lineEnd int) int {
	for p < lineEnd && (src[p] == '&' || src[p] == '!') {
		if src[p] == '!' && p+1 < lineEnd && src[p+1] == '<' {
			for p < lineEnd && src[p] != '>' {
				p++
			}
		}
		for p < lineEnd && src[p] != ' ' && src[p] != '\t' {
			p++
		}
		for p < lineEnd && (src[p] == ' ' || src[p] == '\t') {
			p++
		}
	}
	return p
}

// scalarSpan finds the source bytes of a scalar, its anchor and tag
// included, and reads them back to check they are n. parent is the
// indentation the scalar's continuation lines and block body must be indented
// past: its key's column, or its sequence's dash.
func (s *splicer) scalarSpan(n *yaml.Node, parent int) (scalarLoc, error) {
	start, err := s.t.offset(n.Line, n.Column)
	if err != nil {
		return scalarLoc{}, err
	}
	if n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return s.blockSpan(n, start, parent)
	}
	src := s.t.src
	lineEnd := s.t.ends[n.Line-1]
	p := skipProperties(src, start, lineEnd)
	end := -1
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		if p >= lineEnd || src[p] != '"' {
			return scalarLoc{}, decline("no opening quote")
		}
		for q := p + 1; q < len(src); q++ {
			if src[q] == '\\' {
				q++
				continue
			}
			if src[q] == '"' {
				end = q + 1
				break
			}
		}
	case n.Style&yaml.SingleQuotedStyle != 0:
		if p >= lineEnd || src[p] != '\'' {
			return scalarLoc{}, decline("no opening quote")
		}
		for q := p + 1; q < len(src); q++ {
			if src[q] == '\'' {
				if q+1 < len(src) && src[q+1] == '\'' {
					q++
					continue
				}
				end = q + 1
				break
			}
		}
	default:
		end = s.plainEnd(p, lineEnd, n.Line, parent)
	}
	if end < 0 {
		return scalarLoc{}, decline("an unterminated quoted scalar")
	}
	span := src[start:end]
	var got yaml.Node
	if err := yaml.Unmarshal(span, &got); err != nil || got.Kind != yaml.DocumentNode || len(got.Content) != 1 {
		return scalarLoc{}, decline("the span %q does not read back", span)
	}
	g := got.Content[0]
	wantTag := n.Tag
	if wantTag == "" || wantTag == "!!merge" {
		wantTag = g.Tag
	}
	if g.Kind != yaml.ScalarNode || g.Value != n.Value || g.Tag != wantTag || g.Anchor != n.Anchor {
		return scalarLoc{}, decline("the span %q is not the node", span)
	}
	if _, ok := decodeOne(span); !ok {
		return scalarLoc{}, decline("the span %q is not one document", span)
	}
	return scalarLoc{start: start, end: end, cut: -1}, nil
}

// aliasSpan locates an alias's "*name" text in the source. Unlike a scalar,
// an alias can't carry its own anchor or tag and its name is never quoted,
// so its span is just "*" followed by its name, with nothing to cut: like a
// plain unquoted scalar, it is always exactly one line.
func (s *splicer) aliasSpan(n *yaml.Node) (scalarLoc, error) {
	start, err := s.t.offset(n.Line, n.Column)
	if err != nil {
		return scalarLoc{}, err
	}
	return scalarLoc{start: start, end: start + 1 + len(n.Value), cut: -1}, nil
}

// plainEnd is where a plain scalar starting at p on line ends. It runs to a
// " #" comment or a ": " indicator, and past the end of the line onto every
// continuation line below: one indented past parent that is not a comment or a
// document marker. Blank lines between continuations belong to the scalar
// (they fold to line breaks); blank lines after the last one do not.
func (s *splicer) plainEnd(p, lineEnd, line, parent int) int {
	src := s.t.src
	scan := func(p, lineEnd int) (end int, stopped bool) {
		q := p
		for q < lineEnd {
			ch := src[q]
			if ch == '#' && q > p && (src[q-1] == ' ' || src[q-1] == '\t') {
				stopped = true
				break
			}
			if ch == ':' && (q+1 >= lineEnd || src[q+1] == ' ' || src[q+1] == '\t') {
				stopped = true
				break
			}
			q++
		}
		for q > p && (src[q-1] == ' ' || src[q-1] == '\t') {
			q--
		}
		return q, stopped
	}
	end, stopped := scan(p, lineEnd)
	for l := line + 1; !stopped && l <= s.t.n(); l++ {
		b := s.t.text(l)
		if isBlankText(b) {
			continue
		}
		ind := indentOf(b)
		if ind <= parent || isCommentLine(b) || isDocStart(string(b)) || isDocEnd(string(b)) {
			break
		}
		end, stopped = scan(s.t.starts[l-1]+ind, s.t.ends[l-1])
	}
	return end
}

// blockSpan locates a literal or folded scalar: its properties and header,
// replaced by a new value, and its body below, removed. A keep-chomped block's
// trailing blank lines are its content and go with the body. The header and
// body are read back on their own before they are trusted (blockReproduces).
func (s *splicer) blockSpan(n *yaml.Node, start, parent int) (scalarLoc, error) {
	ls := s.t.starts[n.Line-1]
	line := s.lines[n.Line-1]
	header, idx, indicator, ok := blockHeader(line, start-ls+1)
	if !ok {
		return scalarLoc{}, decline("a block scalar header it cannot read")
	}
	body, last, content, ok := blockBody(s.lines, n.Line, parent, indicator, strings.Contains(header, "+"))
	if !ok || !blockReproduces(header, body, parent, content, n.Value) {
		return scalarLoc{}, decline("a block scalar that does not read back")
	}
	return scalarLoc{start: start, end: ls + idx + len(header), cut: s.t.ends[n.Line-1], cutEnd: s.t.ends[last-1]}, nil
}

// keyColon is the offset just past key's colon. The key is read as the
// source spells it, before any rename.
func (s *splicer) keyColon(key *yaml.Node) (int, error) {
	k := *key
	if snap, ok := s.snap[key]; ok {
		k.Value, k.Tag, k.Style, k.Anchor = snap.value, snap.tag, snap.style, snap.anchor
	}
	loc, err := s.scalarSpan(&k, key.Column-1)
	if err != nil {
		return 0, err
	}
	src, lineEnd := s.t.src, s.t.ends[key.Line-1]
	p := loc.end
	for p < lineEnd && (src[p] == ' ' || src[p] == '\t') {
		p++
	}
	if p >= lineEnd || src[p] != ':' {
		return 0, decline("no colon after the key")
	}
	return p + 1, nil
}

// requireBareColon is keyColon, declined unless nothing but a comment
// follows the colon on key's line — the shared precondition for an edit
// that writes its own text right after it (an empty-collection marker, a
// collection moved onto the key's line).
func (s *splicer) requireBareColon(key *yaml.Node) (int, error) {
	colon, err := s.keyColon(key)
	if err != nil {
		return 0, err
	}
	lineEnd := s.t.ends[key.Line-1]
	if rest := bytes.TrimLeft(s.t.src[colon:lineEnd], " \t"); len(rest) > 0 && rest[0] != '#' {
		return 0, decline("something after the key's colon")
	}
	return colon, nil
}

type entryPos struct {
	off       int
	line      int
	lineStart bool
}

// entryStart finds where an entry begins — its key, or an item's dash — moved
// up over the comment lines directly above it at the same indent. The indent
// is -1 for an entry in compact form, which starts mid-line.
func (s *splicer) entryStart(n *yaml.Node, isMap bool) (entryPos, int, error) {
	off, err := s.t.offset(n.Line, n.Column)
	if err != nil {
		return entryPos{}, 0, err
	}
	src := s.t.src
	line := n.Line
	ls := s.t.starts[line-1]
	if isMap {
		if bytes.Contains(src[ls:off], []byte("?")) {
			return entryPos{}, 0, decline("an explicit key")
		}
	} else {
		q := off - 1
		for q >= ls && src[q] == ' ' {
			q--
		}
		if q < ls {
			if line, q, err = s.dashAbove(n); err != nil {
				return entryPos{}, 0, err
			}
			ls = s.t.starts[line-1]
		} else if src[q] != '-' {
			return entryPos{}, 0, decline("an item whose dash is not on its line")
		}
		off = q
	}
	if len(bytes.Trim(src[ls:off], " ")) != 0 {
		return entryPos{off: off, line: line}, -1, nil
	}
	indent := off - ls
	for line > 1 {
		b := s.t.text(line - 1)
		if !isBlankText(b) && indentOf(b) == indent && isCommentLine(b) {
			line--
			continue
		}
		break
	}
	return entryPos{off: s.t.starts[line-1], line: line, lineStart: true}, indent, nil
}

// dashAbove finds the dash of a sequence item whose content starts on a later
// line: a dash alone on its line, or with only a comment after it, above the
// item past any blank or comment lines. It returns the dash's line and offset.
func (s *splicer) dashAbove(n *yaml.Node) (int, int, error) {
	for l := n.Line - 1; l >= 1; l-- {
		b := s.t.text(l)
		if isBlankText(b) || isCommentLine(b) {
			continue
		}
		if i := bytes.Index(b, []byte(" #")); i >= 0 {
			b = b[:i]
		}
		b = bytes.TrimRight(b, " \t")
		ind := indentOf(b)
		if string(b[ind:]) != "-" || ind >= n.Column-1 {
			break
		}
		return l, s.t.starts[l-1] + ind, nil
	}
	return 0, 0, decline("an item whose dash is not on its line")
}

// lastLine is the last source line a node or anything under it starts on.
func lastLine(n *yaml.Node) int {
	l := n.Line
	for _, c := range n.Content {
		l = max(l, lastLine(c))
	}
	return l
}

// indentOf counts b's leading spaces.
func indentOf(b []byte) int {
	n := 0
	for n < len(b) && b[n] == ' ' {
		n++
	}
	return n
}

func isCommentLine(b []byte) bool {
	return bytes.HasPrefix(bytes.TrimLeft(b, " \t"), []byte("#"))
}

func isBlankText(b []byte) bool { return len(bytes.Trim(b, " \t")) == 0 }
