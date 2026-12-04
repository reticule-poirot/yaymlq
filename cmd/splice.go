package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sort"

	"go.yaml.in/yaml/v4"
)

// Source splicing: an edit rewrites only the bytes it changed.
//
// It finds what the edit changed (changeset.go), locates those nodes' bytes in
// the source, and replaces just them. Every byte the edit did not touch is
// copied — blank lines, comments, quoting, line breaks and block headers
// included — so nothing has to repair what an encoder would lose (#305).
//
// It places these edits itself:
//
//   - a scalar value replaced by a scalar, outside flow collections;
//   - a key renamed, when the key carries no anchor;
//   - a block mapping entry or sequence item deleted, writing `{}` or `[]` on
//     the key's line when it was the collection's only one;
//   - entries added at the end of a block collection, or of a flow collection
//     on one line;
//   - a null turned into a collection, a value replaced by a collection, and a
//     block collection replaced by anything.
//
// This file walks the tree and assembles the edits. Replacing and inserting
// live in splicereplace.go, deleting in splicedelete.go, and finding a node's
// bytes in splicespan.go and spliceflow.go.
//
// Inserted text is rendered by splicerender.go, indented by --indent (or the
// source's detected width) relative to the collection it joins, and by the
// encoder where that declines. Anything else returns errDecline, and walk
// re-renders the smallest node around the change that can stand alone
// (rerender.go).
//
// Every span is read back on its own before it is trusted, and the whole
// result is decoded and compared with the edited tree, document by document
// (spliceverify.go). A document that disagrees is re-rendered whole; one that
// still disagrees fails the edit, and nothing is written.

var errDecline = errors.New("splice declined")

func decline(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errDecline}, a...)...)
}

// edit replaces src[start:end] with text.
type edit struct {
	start, end int
	text       string
	// depth orders two insertions at one offset: the deeper collection's
	// text goes first, since its entries end before its parent's next one.
	depth int
	// doc is the index of the document the edit is in, level the rung of the
	// re-render ladder that wrote it (rerender.go), "" for a splice.
	doc   int
	level string
}

type splicer struct {
	t     *lineTable
	lines []string
	snap  map[*yaml.Node]shallow
	edits []edit
	// keepBlank holds the source lines inside a block scalar's span that is
	// still in the tree: a blank one is the value's content, not spacing a
	// delete may take with it.
	keepBlank map[int]bool
	// indent is how far inserted text nests a block value, eol the line
	// ending it is written with, and indentless whether a block sequence
	// under a key sits at the key's column (detectIndentless).
	indent     int
	eol        string
	indentless bool
	// depth is the nesting of the node walk is visiting, stamped on its edits.
	depth   int
	lastDoc *yaml.Node
	// doc is the index of the document being walked; docLevel marks the
	// documents already re-rendered whole.
	doc      int
	docLevel map[int]bool
	olds     map[*yaml.Node]*yaml.Node
}

// add records an edit at the current depth, dropping one that does nothing.
func (s *splicer) add(start, end int, text string) {
	if start == end && text == "" {
		return
	}
	s.edits = append(s.edits, edit{start: start, end: end, text: text, depth: s.depth, doc: s.doc})
}

// addLevel records a re-rendered span.
func (s *splicer) addLevel(start, end int, text, level string) {
	if rerenderMangle != nil {
		text = rerenderMangle(level, text)
	}
	s.edits = append(s.edits, edit{start: start, end: end, text: text, depth: s.depth, doc: s.doc, level: level})
}

// scalarLoc is where a scalar sits in the source. A replace rewrites
// [start, end); a block scalar's body also has to go, which is [cut, cutEnd),
// kept separate so a comment on the header line between the two survives.
// cut is -1 for every other scalar.
type scalarLoc struct {
	start, end, cut, cutEnd int
}

// spliceEdit returns src with the changes the mutation made to docs since
// snap spliced in. indent is how far inserted text nests a block value. lines
// is src split by sourceLines, which applyEdit already did once for indent
// detection — passed in rather than split again here, the whole input split
// only once per edit instead of twice. An error wrapping errDecline is a
// source the splice cannot read at all (a byte order mark); errUnwritable is
// an edit whose document does not read back even re-rendered whole.
func spliceEdit(src []byte, lines []string, docs []*yaml.Node, snap map[*yaml.Node]shallow, indent int) ([]byte, error) {
	out, _, err := spliceLines(src, lines, docs, snap, indent)
	return out, err
}

// splice is spliceEdit, also returning the edits it made, for the tests that
// hold a splice to touching nothing outside them. It splits src itself,
// since a test calling it directly has no indent-detection split to reuse.
func splice(src []byte, docs []*yaml.Node, snap map[*yaml.Node]shallow, indent int) ([]byte, []edit, error) {
	return spliceLines(src, sourceLines(src), docs, snap, indent)
}

// spliceLines is splice, taking src's lines (sourceLines(src)) as a
// parameter instead of splitting src itself.
func spliceLines(src []byte, lines []string, docs []*yaml.Node, snap map[*yaml.Node]shallow, indent int) ([]byte, []edit, error) {
	// Node columns are counted in the decoded text; a BOM or a UTF-16
	// encoding puts the source's bytes somewhere else. trySplice already
	// sets the UTF-8 BOM aside before calling in from applyEdit's real
	// path, so this never fires there — it stays as the guard for any
	// caller (today, only tests) that passes src through unstripped.
	for _, bom := range []string{"\xef\xbb\xbf", "\xff\xfe", "\xfe\xff"} {
		if bytes.HasPrefix(src, []byte(bom)) {
			return nil, nil, decline("byte order mark")
		}
	}
	if len(docs) == 0 {
		return nil, nil, decline("no documents")
	}
	s := &splicer{t: newLineTable(src), lines: lines, snap: snap, keepBlank: map[int]bool{},
		indent: indent, eol: sourceLineEnding(src), indentless: detectIndentless(docs, snap), lastDoc: docs[len(docs)-1],
		docLevel: map[int]bool{}, olds: map[*yaml.Node]*yaml.Node{}}
	if s.eol == "" {
		s.eol = "\n"
	}
	for _, b := range recordBlockScalars(docs, s.lines) {
		for l := b.first; l <= b.last; l++ {
			s.keepBlank[l] = true
		}
	}
	for i, d := range docs {
		s.doc = i
		if err := s.walk(d, nil, nil, false, 0); err != nil {
			return nil, nil, unwritable(i, err)
		}
	}
	for round := 0; ; round++ {
		res, overlap := s.assemble()
		var bad []bool
		ok := !overlap
		if ok {
			bad, ok = verifyDocs(res, docs)
		}
		if !ok {
			// Nothing names the document at fault: every one with an edit
			// is suspect.
			bad = make([]bool, len(docs))
			for _, e := range s.edits {
				bad[e.doc] = true
			}
		}
		redo := false
		for i, b := range bad {
			if !b {
				continue
			}
			if s.docLevel[i] || round > 0 {
				return nil, nil, unwritable(i, nil)
			}
			redo = true
			kept := s.edits[:0]
			for _, e := range s.edits {
				if e.doc != i {
					kept = append(kept, e)
				}
			}
			s.edits = kept
			s.doc, s.depth = i, 0
			if err := s.rerenderDoc(docs[i]); err != nil {
				return nil, nil, unwritable(i, err)
			}
		}
		if !redo {
			if !ok {
				// No document was bad and yet the stream did not verify:
				// the edits are not to blame.
				return nil, nil, unwritable(0, nil)
			}
			return res, s.edits, nil
		}
	}
}

// assemble writes the source with the edits in place; overlap is two edits
// claiming the same bytes.
func (s *splicer) assemble() (res []byte, overlap bool) {
	sort.SliceStable(s.edits, func(i, j int) bool {
		a, b := s.edits[i], s.edits[j]
		if a.start != b.start {
			return a.start < b.start
		}
		return a.depth > b.depth
	})
	src := s.t.src
	var out bytes.Buffer
	pos := 0
	for _, e := range s.edits {
		if e.start < pos || e.end > len(src) || e.start > e.end {
			return nil, true
		}
		out.Write(src[pos:e.start])
		out.WriteString(e.text)
		pos = e.end
	}
	out.Write(src[pos:])
	return out.Bytes(), false
}

// walk visits n, whose parent is parent and, when n is a mapping value, whose
// key is key. flow is whether n sits inside a flow collection, depth how deep
// n is. A change the splice declines drops what n recorded and re-renders n
// (rerender.go); a node that cannot be re-rendered on its own passes the
// decline up to its parent.
func (s *splicer) walk(n, parent, key *yaml.Node, flow bool, depth int) error {
	mark := len(s.edits)
	err := s.visit(n, parent, key, flow, depth)
	forced := err == nil && forceRerender != nil && forceRerender(n)
	if err == nil && !forced {
		return nil
	}
	if err != nil && !errors.Is(err, errDecline) {
		return err
	}
	var spliced []edit
	if forced {
		spliced = slices.Clone(s.edits[mark:])
	}
	s.edits = s.edits[:mark]
	s.depth = depth
	if rerr := s.rerender(n, parent, key, flow); rerr != nil {
		if forced {
			// The hook asked for a re-render this node cannot have; the
			// splice stands. Its edits are kept rather than walked again,
			// which would double the work at every level of the subtree.
			s.edits = append(s.edits[:mark], spliced...)
			return nil
		}
		return rerr
	}
	return nil
}

func (s *splicer) visit(n, parent, key *yaml.Node, flow bool, depth int) error {
	old, known := s.snap[n]
	if !known {
		return decline("a node the edit brought in")
	}
	s.depth = depth
	inFlow := flow || n.Style&yaml.FlowStyle != 0
	if ownChanged(old, n) {
		// ymledit turns a null into a mapping in place, so the node keeps its
		// address and everything under it is new.
		if old.kind == yaml.ScalarNode && old.tag == "!!null" && n.Kind != yaml.ScalarNode {
			return s.nullToCollection(n, parent, key, old, flow)
		}
		if err := s.renamed(n, parent, old, flow); err != nil {
			return err
		}
	}
	if contentChanged(old, n) {
		if err := s.container(n, key, old, flow); err != nil {
			return err
		}
	}
	for i, c := range n.Content {
		if _, ok := s.snap[c]; !ok {
			continue // brought in by the edit, and container has handled it
		}
		var k *yaml.Node
		if n.Kind == yaml.MappingNode && i%2 == 1 {
			k = n.Content[i-1]
		}
		if err := s.walk(c, n, k, inFlow, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// renamed handles a node whose own fields changed, which a verb does only to a
// key it renames.
func (s *splicer) renamed(n, parent *yaml.Node, old shallow, flow bool) error {
	if flow {
		return decline("a change inside a flow collection")
	}
	if n.Kind != yaml.ScalarNode || old.kind != yaml.ScalarNode || parent == nil || parent.Kind != yaml.MappingNode {
		return decline("an in-place change to a node that is not a key")
	}
	isKey := false
	for i := 0; i < len(parent.Content); i += 2 {
		if parent.Content[i] == n {
			isKey = true
		}
	}
	if !isKey {
		return decline("an in-place change to a value")
	}
	if old.anchor != "" {
		return decline("an anchored key")
	}
	was := *n
	was.Kind, was.Tag, was.Value, was.Anchor, was.Style = old.kind, old.tag, old.value, old.anchor, old.style
	loc, err := s.scalarSpan(&was, n.Column-1)
	if err != nil {
		return err
	}
	if loc.cut >= 0 {
		return decline("a block scalar key")
	}
	text, err := renderScalar(n, true)
	if err != nil {
		return err
	}
	s.add(loc.start, loc.end, text)
	return nil
}

// container handles a collection whose child list changed: one value
// replaced, one entry removed, or entries added at the end. key is the
// collection's own key when it is a mapping value; flow is whether the
// collection sits inside a flow collection.
func (s *splicer) container(n, key *yaml.Node, old shallow, flow bool) error {
	if flow {
		return decline("a change inside a flow collection")
	}
	step := 1
	switch n.Kind {
	case yaml.MappingNode:
		step = 2
	case yaml.SequenceNode:
	default:
		return decline("a content change to a %v", n.Kind)
	}
	added := len(n.Content) > len(old.content) && samePtrs(old.content, n.Content[:len(old.content)])
	if n.Style&yaml.FlowStyle != 0 {
		if added {
			return s.flowInsert(n, n.Content[len(old.content):], step)
		}
		return decline("a change inside a flow collection")
	}
	if added {
		return s.insertEntries(n, old.content, n.Content[len(old.content):], step)
	}
	if len(old.content) == len(n.Content) {
		changed := -1
		for i := range n.Content {
			if old.content[i] == n.Content[i] {
				continue
			}
			if (step == 2 && i%2 == 0) || changed >= 0 {
				return decline("more than one value replaced")
			}
			changed = i
		}
		return s.replaceValue(n, old.content, changed, step)
	}
	if len(old.content) == len(n.Content)+step {
		// Find where old and new first diverge, one entry at a time (step
		// is 1 or 2, so each comparison is O(1)) instead of rebuilding a
		// full copy of "the rest of old.content" for every candidate
		// deletion index to compare against n.Content in full — O(n)
		// instead of O(n²), with no allocation, for a delete near the end
		// of a large mapping or sequence (#331). Every entry before the
		// divergence is untouched, so it is the deleted entry's position
		// whenever the remainder past it still lines up with n.Content.
		i := 0
		for i < len(n.Content) && samePtrs(old.content[i:i+step], n.Content[i:i+step]) {
			i += step
		}
		if samePtrs(old.content[i+step:], n.Content[i:]) {
			return s.deleteEntry(n, key, old.content, i, step)
		}
	}
	return decline("a collection change other than a replace, a delete or an insertion")
}
