package cmd

import (
	"bytes"
	"strings"

	"go.yaml.in/yaml/v4"
)

// replaceValue splices the rendering of coll's new value i over old[i], the
// value it replaced.
func (s *splicer) replaceValue(coll *yaml.Node, old []*yaml.Node, i, step int) error {
	oldN, newN := old[i], coll.Content[i]
	// The indentation a value's continuation lines and block body are
	// measured against: its key's column, or its sequence's dash.
	parent := coll.Column - 1
	var key *yaml.Node
	if step == 2 {
		key = old[i-1]
		parent = key.Column - 1
	} else if _, ind, err := s.entryStart(oldN, false); err == nil && ind >= 0 {
		// A sequence reports the column of its anchor or tag when it has
		// one, not its dash's.
		parent = ind
	}
	// ymledit carries the old value's comments onto the new one; anything
	// else is a comment the value brought, which the span cannot hold.
	if newN.LineComment != oldN.LineComment || newN.HeadComment != oldN.HeadComment || newN.FootComment != oldN.FootComment {
		return decline("the value brings its own comment")
	}
	head, body, err := s.valueLines(newN, step == 1)
	if err != nil {
		return err
	}
	text := placeLines(body, parent, s.eol)
	switch {
	case oldN.Kind == yaml.ScalarNode || oldN.Kind == yaml.AliasNode || oldN.Style&yaml.FlowStyle != 0:
		var loc scalarLoc
		switch oldN.Kind {
		case yaml.ScalarNode:
			loc, err = s.scalarSpan(oldN, parent)
		case yaml.AliasNode:
			loc, err = s.aliasSpan(oldN)
		default:
			loc, _, err = s.flowSpan(oldN)
		}
		if err != nil {
			return err
		}
		if head == "" {
			// The value starts below its key: the colon ends the line.
			if key == nil {
				return decline("a value with nothing on its dash's line")
			}
			colon, err := s.keyColon(key)
			if err != nil {
				return err
			}
			s.add(colon, loc.end, "")
		} else {
			s.add(loc.start, loc.end, head)
		}
		switch {
		case loc.cut >= 0 && len(body) > 0:
			s.add(loc.cut, loc.cutEnd, s.eol+text)
		case loc.cut >= 0:
			s.add(loc.cut, loc.cutEnd, "")
		case len(body) > 0:
			at := s.t.ends[s.t.lineOf(loc.end)-1]
			s.add(at, at, s.eol+text)
		}
		return nil
	case oldN.Kind == yaml.MappingNode || oldN.Kind == yaml.SequenceNode:
		if oldN.Anchor != "" || (oldN.Tag != "!!map" && oldN.Tag != "!!seq") {
			return decline("a replaced collection with properties")
		}
		if key == nil {
			return s.replaceItem(coll, old, i, head, body)
		}
		colon, err := s.requireBareColon(key)
		if err != nil {
			return err
		}
		keyEnd := s.t.ends[key.Line-1]
		last, err := s.entryEnd(coll, old, i-1, step, key.Column-1)
		if err != nil {
			return err
		}
		if last <= key.Line {
			return decline("a block collection on its key's line")
		}
		if head != "" {
			s.add(colon, colon, " "+head)
		}
		if len(body) > 0 {
			text = s.eol + text
		}
		s.add(keyEnd, s.t.ends[last-1], text)
		return nil
	}
	return decline("replacing a %v", oldN.Kind)
}

// replaceItem replaces block sequence item i of old, a block collection, with
// head on its dash's line and body below it: everything after the dash
// through the item's last line goes.
func (s *splicer) replaceItem(coll *yaml.Node, old []*yaml.Node, i int, head string, body []string) error {
	_, indent, err := s.entryStart(old[i], false)
	if err != nil {
		return err
	}
	if indent < 0 || head == "" {
		return decline("a compact item replaced, or a value that does not start on the dash's line")
	}
	line, dash := old[i].Line, s.t.starts[old[i].Line-1]+indent
	if b := s.t.text(line); indentOf(b) != indent || b[indent] != '-' {
		if line, dash, err = s.dashAbove(old[i]); err != nil {
			return err
		}
	}
	if line != old[i].Line && !isBlankText(s.t.src[dash+1:s.t.ends[line-1]]) {
		return decline("a comment on a lone dash")
	}
	last, err := s.entryEnd(coll, old, i, 1, indent)
	if err != nil {
		return err
	}
	text := " " + head
	if len(body) > 0 {
		text += s.eol + placeLines(body, indent, s.eol)
	}
	s.add(dash+1, s.t.ends[last-1], text)
	return nil
}

// insertEntries writes added, new entries at the end of a block collection,
// below the last of old, its entries before the edit.
func (s *splicer) insertEntries(coll *yaml.Node, old, added []*yaml.Node, step int) error {
	if len(old) == 0 {
		return decline("an insertion into an empty block collection")
	}
	isMap := step == 2
	lastI := len(old) - step
	_, col, err := s.entryStart(old[lastI], isMap)
	if err != nil {
		return err
	}
	if isMap {
		col = old[lastI].Column - 1
	} else if col < 0 {
		return decline("an insertion after a compact item")
	}
	last, err := s.entryEnd(coll, old, lastI, step, col)
	if err != nil {
		return err
	}
	var lines []string
	for j := 0; j < len(added); j += step {
		var v *yaml.Node
		if isMap {
			v = added[j+1]
		}
		ls, err := s.entryLines(added[j], v)
		if err != nil {
			return err
		}
		lines = append(lines, ls...)
	}
	// Inserted after the last entry's own line break, not before it
	// (ends[last-1], the position its content ends and the break starts):
	// splicing the separator there would cut the break away from the line
	// it terminates and reattach it after the new entry instead — the same
	// bytes on a uniformly-ended source, but on one that mixes endings it
	// silently rewrote an untouched line's own terminator to s.eol (#327).
	// When the last entry has no break at all (no trailing newline), brk
	// and ends are the same position, and the leading separator below
	// supplies the one line break the file needs.
	hadBreak := s.t.brk[last-1] != s.t.ends[last-1]
	at := s.t.brk[last-1]
	text := placeLines(lines, col, s.eol)
	if hadBreak {
		text += s.eol
	} else {
		text = s.eol + text
	}
	s.add(at, at, text)
	return nil
}

// flowInsert writes added, new entries at the end of a flow collection that
// opens and closes on one line.
func (s *splicer) flowInsert(coll *yaml.Node, added []*yaml.Node, step int) error {
	loc, open, err := s.flowSpan(coll)
	if err != nil {
		return err
	}
	src := s.t.src
	if bytes.ContainsAny(src[open:loc.end], "\r\n") {
		return decline("an insertion into a flow collection over several lines")
	}
	p := loc.end - 1
	for p > open+1 && (src[p-1] == ' ' || src[p-1] == '\t') {
		p--
	}
	var parts []string
	for j := 0; j < len(added); j += step {
		var k, v *yaml.Node = added[j], nil
		if step == 2 {
			v = added[j+1]
		}
		if err := checkNew(k, false); err != nil {
			return err
		}
		if v != nil {
			if err := checkNew(v, false); err != nil {
				return err
			}
		}
		t, err := flowEntry(k, v)
		if err != nil {
			return err
		}
		parts = append(parts, t)
	}
	text := strings.Join(parts, ", ")
	switch {
	case p > open+1 && src[p-1] == ',': // a trailing comma
		text = " " + text
	case p > open+1:
		text = ", " + text
	}
	s.add(p, p, text)
	return nil
}

// flowSpan finds a flow collection, which may run over several lines: from
// its anchor or tag, or its opening bracket when it has neither, through its
// closing bracket. open is where the opening bracket is.
func (s *splicer) flowSpan(n *yaml.Node) (loc scalarLoc, open int, err error) {
	start, err := s.t.offset(n.Line, n.Column)
	if err != nil {
		return scalarLoc{}, 0, err
	}
	src, lineEnd := s.t.src, s.t.ends[n.Line-1]
	open = skipProperties(src, start, lineEnd)
	if open >= lineEnd || (src[open] != '[' && src[open] != '{') {
		return scalarLoc{}, 0, decline("a flow collection that does not start with its bracket")
	}
	ls := s.t.starts[n.Line-1]
	text, ok := flowExtent(s.lines, n.Line, open-ls+1)
	if !ok {
		return scalarLoc{}, 0, decline("a flow collection whose end cannot be found")
	}
	end := open + len(text[0])
	if k := len(text); k > 1 {
		end = s.t.starts[n.Line+k-2] + len(text[k-1])
	}
	return scalarLoc{start: start, end: end, cut: -1}, open, nil
}

// nullToCollection handles a null that the edit turned into a collection in
// place: the null's spelling goes, and the collection's text takes its place.
func (s *splicer) nullToCollection(n, parent, key *yaml.Node, old shallow, flow bool) error {
	if flow {
		return decline("a change inside a flow collection")
	}
	if old.anchor != "" {
		return decline("an anchored null")
	}
	render := func() ([]string, error) {
		if err := checkNew(n, true); err != nil {
			return nil, err
		}
		lines, _, err := s.render(n)
		return lines, err
	}
	switch {
	case parent != nil && parent.Kind == yaml.DocumentNode && old.value == "" && old.style == 0:
		lines, err := render()
		if err != nil {
			return err
		}
		return s.fillDocument(parent, lines)
	case parent != nil && parent.Kind == yaml.DocumentNode:
		was := yaml.Node{Kind: yaml.ScalarNode, Tag: old.tag, Value: old.value, Style: old.style, Line: old.row, Column: old.col}
		loc, err := s.scalarSpan(&was, -1)
		if err != nil {
			return err
		}
		if loc.cut >= 0 {
			return decline("a block scalar null")
		}
		lines, err := render()
		if err != nil {
			return err
		}
		s.add(loc.start, loc.end, strings.Join(lines, s.eol))
		return nil
	case key != nil:
		colon, err := s.keyColon(key)
		if err != nil {
			return err
		}
		src, lineEnd := s.t.src, s.t.ends[key.Line-1]
		p := colon
		for p < lineEnd && (src[p] == ' ' || src[p] == '\t') {
			p++
		}
		q := p
		for q < lineEnd && (src[q] != '#' || (q > p && src[q-1] != ' ' && src[q-1] != '\t')) {
			q++
		}
		for q > p && (src[q-1] == ' ' || src[q-1] == '\t') {
			q--
		}
		if q > p {
			var got yaml.Node
			if err := yaml.Unmarshal(src[p:q], &got); err != nil || len(got.Content) != 1 ||
				got.Content[0].Tag != "!!null" || got.Content[0].Anchor != "" {
				return decline("the null after the key does not read back")
			}
		} else {
			q = colon
		}
		head, body, err := s.valueLines(n, false)
		if err != nil {
			return err
		}
		if head != "" {
			head = " " + head
		}
		s.add(colon, q, head)
		if len(body) > 0 {
			s.add(lineEnd, lineEnd, s.eol+placeLines(body, key.Column-1, s.eol))
		}
		return nil
	}
	return decline("a null sequence item turned into a collection")
}

// fillDocument writes the root an edit gave an empty document. Its null has
// no spelling to replace, so the text can go only at the end of the source,
// which is why only the last document is filled here; any other is
// re-rendered whole (rerenderDoc).
func (s *splicer) fillDocument(doc *yaml.Node, lines []string) error {
	if doc != s.lastDoc {
		return decline("filling an empty document that is not the last")
	}
	text := strings.Join(lines, s.eol)
	end := len(s.t.src)
	if n := s.t.n(); n > 1 && s.t.starts[n-1] == end {
		text += s.eol
	} else {
		text = s.eol + text
	}
	s.add(end, end, text)
	return nil
}
