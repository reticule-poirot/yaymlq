package cmd

import "go.yaml.in/yaml/v4"

// deleteEntry removes block mapping pair i (the content index of its key) or
// block sequence item i from old, the collection's children before the edit,
// together with the comment lines directly above it.
func (s *splicer) deleteEntry(parent, key *yaml.Node, old []*yaml.Node, i, step int) error {
	isMap := step == 2
	start, indent, err := s.entryStart(old[i], isMap)
	if err != nil {
		return err
	}
	if i+step < len(old) {
		next, nextIndent, err := s.entryStart(old[i+step], isMap)
		if err != nil {
			return err
		}
		if indent < 0 {
			// A compact first entry ("- a: 1"): pull the next one up onto
			// this line.
			nextOff, err := s.t.offset(old[i+step].Line, old[i+step].Column)
			if err != nil {
				return err
			}
			if !isMap || old[i+step].Column != old[i].Column || next.line != old[i+step].Line {
				return decline("a compact entry with a sibling unlike it")
			}
			s.add(start.off, nextOff, "")
			return nil
		}
		if nextIndent != indent {
			return decline("siblings at different indents")
		}
		s.add(start.off, next.off, "")
		return nil
	}
	if !start.lineStart {
		return decline("a last entry that does not start its line")
	}
	empty := len(old) == step
	var empt edit
	if empty {
		if empt, err = s.emptyMarker(parent, key, start.line); err != nil {
			return err
		}
	}
	last, err := s.entryEnd(parent, old, i, step, indent)
	if err != nil {
		return err
	}
	// And from the blank lines above it, which separated it from what is left.
	first := start.line
	for first > 1 && isBlankText(s.t.text(first-1)) && !s.keepBlank[first-1] {
		first--
	}
	s.add(s.t.starts[first-1], s.t.brk[last-1], "")
	if empty {
		s.add(empt.start, empt.end, empt.text)
	}
	return nil
}

// entryEnd is the last source line of entry i of old, a block collection's
// children (the key's index for a mapping), whose key or dash is at indent:
// every line indented past it, or, for an indentless sequence value, through
// its dash lines, and the trailing blank lines of a keep-chomped block it
// owns.
func (s *splicer) entryEnd(parent *yaml.Node, old []*yaml.Node, i, step, indent int) (int, error) {
	isMap := step == 2
	// The last entry runs through every line indented past it, or, for an
	// indentless sequence value, through its dash lines.
	last := lastLine(old[i])
	if isMap {
		last = max(last, lastLine(old[i+1]))
	}
	// yaml.v4 can place an empty node on the line after the last one.
	if last > s.t.n() {
		return 0, decline("an entry that ends past the source")
	}
	// A keep-chomped block in the entry owns the blank lines below it.
	var own []blockScalar
	if isMap {
		considerBlockScalar(old[i+1], old[i].Column-1, s.lines, &own)
		walkBlockScalars(old[i+1], s.lines, &own)
	} else {
		considerBlockScalar(old[i], parent.Column-1, s.lines, &own)
		walkBlockScalars(old[i], s.lines, &own)
	}
	for _, b := range own {
		last = max(last, b.last)
	}
	indentless := isMap && old[i+1].Kind == yaml.SequenceNode && old[i+1].Style&yaml.FlowStyle == 0 && old[i+1].Column == old[i].Column
	for l := last + 1; l <= s.t.n(); l++ {
		b := s.t.text(l)
		if isBlankText(b) {
			continue
		}
		ind := indentOf(b)
		if ind > indent || (indentless && ind == indent && b[ind] == '-') {
			last = l
			continue
		}
		break
	}
	return last, nil
}

// emptyMarker is the edit that writes "{}" or "[]" after key's colon, for a
// collection whose only entry is being deleted: with the entry's lines gone,
// the key would otherwise be left holding null.
func (s *splicer) emptyMarker(coll, key *yaml.Node, entryLine int) (edit, error) {
	if key == nil {
		return edit{}, decline("emptying a collection that is not a mapping value")
	}
	if coll.Anchor != "" || (coll.Tag != "!!map" && coll.Tag != "!!seq") {
		return edit{}, decline("emptying a collection with properties")
	}
	if key.Line >= entryLine {
		return edit{}, decline("emptying a collection that starts on its key's line")
	}
	p, err := s.requireBareColon(key)
	if err != nil {
		return edit{}, err
	}
	marker := " {}"
	if coll.Kind == yaml.SequenceNode {
		marker = " []"
	}
	return edit{start: p, end: p, text: marker}, nil
}
