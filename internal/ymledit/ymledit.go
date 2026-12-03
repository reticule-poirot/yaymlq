// Package ymledit performs in-place edits on a YAML document tree while
// preserving comments, key order, and formatting.
package ymledit

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
	"go.yaml.in/yaml/v4"
)

// ErrUnsupported is returned for path shapes that Set and Delete cannot handle
// (wildcards, or the empty "whole document" path).
var ErrUnsupported = errors.New("unsupported path")

// ErrAnchored is returned when an edit would discard a node that carries a
// YAML anchor (`&name`) referenced elsewhere in the document via an alias
// (`*name`) or merge key (`<<: *name`). Overwriting or removing that node
// would leave the alias dangling, so Set and Delete refuse rather than
// silently writing a document that fails to parse back.
var ErrAnchored = errors.New("node has an anchor referenced elsewhere in the document")

// ErrMergedKey is returned when a path's last key is not in the mapping that
// answers for it but arrives there through a merge key (`<<: *anchor`). The
// edit is impossible — there is no key in this mapping to delete, rename or
// append to — while the document plainly has the path, since a read resolves
// it through the merge.
//
// It carries no ErrNotResolved for the same reason ErrUnsupported and
// ErrAnchored don't: it is wrong about the edit rather than about the
// document. Skipping such a document under --all-docs and then reporting that
// nothing matched would name the wrong problem, and the key is there to read.
//
// Before #240 this case borrowed KeyError, so an edit answered "no such key"
// — with a "did you mean" suggesting a different key — for a key the same
// tool had just returned a value for.
var ErrMergedKey = errors.New("key is inherited through a merge key")

// ErrAliased is returned when a path descends into a plain alias node
// (`*name`), as opposed to a merge key (`<<: *name`). A read resolves an
// alias transparently, but an edit cannot land on one — there is no source
// line of the node's own to change, only the anchor's — so Set, Delete,
// Rename and Append refuse with the same remedy noSuchKey gives for a merge
// key: edit where the anchor is defined.
//
// It carries no ErrNotResolved for the same reason ErrMergedKey doesn't: the
// document has the path, the edit alone is impossible.
var ErrAliased = errors.New("key is reached through an alias, not a merge key")

// ErrNotResolved marks an error as "this document doesn't have that path" —
// a missing key, a scalar or list where a mapping was expected, an index out
// of range, an empty document. It is what lets a caller editing a whole
// stream skip a document the path isn't in, and is deliberately *not* carried
// by ErrUnsupported or ErrAnchored: those are wrong about the edit rather
// than about the document, so they are true of every document and must be
// reported rather than skipped (#170).
//
// The read side's equivalent is query.ErrNotFound. Separate sentinels for the
// same reason KeyError and query.NotFoundError are separate types: one walks
// decoded values, the other a node tree, and they share no resolution code.
var ErrNotResolved = errors.New("path did not resolve")

// ErrAmbiguousKey is returned when a segment answers to two keys of one
// mapping (see keyNames). It carries no ErrNotResolved for the same reason
// ErrMergedKey doesn't: the document has the path, only the edit can't pick.
//
// query.ErrAmbiguousKey is the read side's counterpart, with the same message
// but a narrower rule: a read matches a key only by its decoded spelling,
// where an edit also matches it as written. Separate for the reason
// ErrNotResolved and query.ErrNotFound are.
var ErrAmbiguousKey = errors.New("path names more than one key")

// notResolvedError tags an error with ErrNotResolved without changing what it
// prints, the same contract cmd's classifiedError has for exit codes:
// Error() delegates straight through, so tagging is invisible to a reader and
// visible only to errors.Is. Unwrap returns both, so errors.As still finds a
// wrapped *KeyError.
type notResolvedError struct{ err error }

func (e *notResolvedError) Error() string   { return e.err.Error() }
func (e *notResolvedError) Unwrap() []error { return []error{e.err, ErrNotResolved} }

// notResolved tags err, which must be non-nil.
func notResolved(err error) error { return &notResolvedError{err} }

// KeyError reports a path segment naming a key that the mapping it reached
// doesn't have — what Delete, Rename and Append return instead of editing
// something the caller didn't ask for. (Set creates a missing key rather
// than failing, so it never produces one; see #164.)
//
// Available lists that mapping's keys, sorted and deduplicated, so a caller
// can say what *was* there instead of sending the user back for a second
// command to find out. It is non-nil whenever a key lookup is what failed,
// an empty mapping included, which is how a caller tells that apart from an
// error with nothing to offer. Sorted rather than left in document order to
// match what `keys` prints and what a read miss offers, so the two halves of
// the CLI don't disagree about how keys are listed.
//
// Deliberately a separate type from query.NotFoundError rather than a shared
// one: query walks decoded `any` values and this walks a *yaml.Node tree,
// and the two have never shared resolution code. cmd handles both, which is
// cheaper than a dependency between them.
type KeyError struct {
	Path      []pathexpr.Segment
	Available []string
}

func (e *KeyError) Error() string {
	return fmt.Sprintf("%s: no such key", pathexpr.Format(e.Path))
}

// Unwrap tags a missing key as a path that didn't resolve, so a caller
// editing a whole stream can skip the document (#170) with the same check it
// uses for the other shapes.
func (e *KeyError) Unwrap() error { return ErrNotResolved }

// aliasRemedy is the check set and resolve both make before refusing a
// plain alias outright as "not a mapping"/"not a list": it gets its own
// message naming the anchor to edit instead, the same remedy noSuchKey
// gives for a merge key.
func aliasRemedy(segs []pathexpr.Segment, i int, cur *yaml.Node) error {
	if cur.Kind != yaml.AliasNode {
		return nil
	}
	return fmt.Errorf("%w: %s: through alias %q; edit it where the anchor is defined",
		ErrAliased, atSeg(segs, i), cur.Value)
}

// noSuchKey builds the error for a key segs[i] names that mapping m doesn't
// have — a KeyError, unless m merges the key in from elsewhere, in which case
// the key exists to read and only the edit is impossible (#240).
func noSuchKey(segs []pathexpr.Segment, i int, m *yaml.Node) error {
	if anchor, ok := mergedFrom(m, answersTo(segs[i].Key), 0); ok {
		return mergedKeyError(segs, i, anchor)
	}
	return &KeyError{
		Path:      slices.Clone(segs[:i+1]),
		Available: mappingKeys(m),
	}
}

func mergedKeyError(segs []pathexpr.Segment, i int, anchor string) error {
	return fmt.Errorf("%w: %s: from anchor %q; edit it where the anchor is defined",
		ErrMergedKey, atSeg(segs, i), anchor)
}

// maxMergeDepth bounds the merge chain mergedFrom follows. A YAML alias can
// only name an anchor already defined above it, so a cycle cannot be parsed
// and this is unreachable in a real document — it is here so a hand-built
// tree, which the fuzzers and ymledit's own callers can produce, cannot spin.
const maxMergeDepth = 100

// mergedFrom reports the anchor through which m inherits a key match accepts,
// when m has a merge key (`<<`) whose target holds one. The anchor is the
// useful half of the refusal: the key is editable, just not here.
func mergedFrom(m *yaml.Node, match func(*yaml.Node) bool, depth int) (string, bool) {
	if depth > maxMergeDepth || m.Kind != yaml.MappingNode {
		return "", false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != "<<" {
			continue
		}
		// One alias, or a sequence of them for a multi-source merge
		// (`<<: [*a, *b]`), which YAML resolves left to right.
		sources := []*yaml.Node{m.Content[i+1]}
		if m.Content[i+1].Kind == yaml.SequenceNode {
			sources = m.Content[i+1].Content
		}
		for _, src := range sources {
			if anchor, ok := holdsKey(src, match, depth+1); ok {
				return anchor, true
			}
		}
	}
	return "", false
}

// holdsKey reports whether the mapping an alias points at has a key match
// accepts, directly or through a merge key of its own, and names the anchor this path went
// through rather than the innermost one: that is the name written at the
// merge the caller is looking at.
func holdsKey(n *yaml.Node, match func(*yaml.Node) bool, depth int) (string, bool) {
	anchor, target := n.Anchor, n
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		anchor, target = n.Value, n.Alias
	}
	if target.Kind != yaml.MappingNode {
		return "", false
	}
	for i := 0; i+1 < len(target.Content); i += 2 {
		if match(target.Content[i]) {
			return anchor, true
		}
	}
	if _, ok := mergedFrom(target, match, depth); ok {
		return anchor, true
	}
	return "", false
}

// keyNames is the two spellings a key answers to: as written, and as a read
// spells it (pathexpr.KeyText of the decoded value), so a path a read prints for
// `1.0` or `~` reaches that key instead of creating a new one (#381). An alias
// key is the key it names; its anchor's name is no spelling of it. A timestamp
// has only the written spelling, because reads keep timestamps as their source
// text (#321).
func keyNames(k *yaml.Node) (written, decoded string) {
	if k.Kind == yaml.AliasNode && k.Alias != nil {
		k = k.Alias
	}
	if k.Kind != yaml.ScalarNode {
		return k.Value, k.Value
	}
	switch k.ShortTag() {
	case "!!str", "!!merge", "!!timestamp":
		return k.Value, k.Value
	}
	var v any
	if err := k.Decode(&v); err != nil {
		return k.Value, k.Value
	}
	return k.Value, pathexpr.KeyText(v)
}

func answersTo(key string) func(*yaml.Node) bool {
	return func(k *yaml.Node) bool {
		written, decoded := keyNames(k)
		return written == key || decoded == key
	}
}

func writtenAs(key string) func(*yaml.Node) bool {
	return func(k *yaml.Node) bool {
		written, _ := keyNames(k)
		return written == key
	}
}

// mappingKeys returns m's keys, sorted and deduplicated. A well-formed
// document has no duplicates, but a hand-built or hand-edited tree can, and
// offering the same key twice reads like a bug in the tool rather than in
// the input.
func mappingKeys(m *yaml.Node) []string {
	keys := make([]string, 0, len(m.Content)/2)
	for i := 0; i+1 < len(m.Content); i += 2 {
		written, _ := keyNames(m.Content[i])
		keys = append(keys, written)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// EditIndex caches, for one document, state that Set/Delete/Append/Rename
// would otherwise recompute by walking the document from scratch on every
// call: a mapping's key -> value-position lookup, and which anchor names are
// currently referenced by an alias or merge key anywhere in the document.
// Passing the same *EditIndex to a run of calls against the same doc (a
// batch of edits from the same script — see cmd/apply.go) keeps each call's
// cost proportional to what it actually touches instead of the whole
// document; passing nil (every single-op command) disables the cache
// entirely, and every call falls back to exactly the fresh, from-scratch
// walk this package has always done.
//
// The cache stays correct across mutations by being updated at each point
// where a call actually adds, removes, or renames a mapping entry, or
// discards/inserts a subtree that might carry anchor references — not by
// invalidating and rebuilding it, which would give back the cost this
// exists to avoid. The one case that's cheaper to give up on than to track
// precisely is a key removal, which shifts every later key in that
// mapping's Content down by two slots: rather than re-index all of them,
// that one mapping's key cache is dropped and lazily rebuilt (one full
// scan) the next time it's looked up — still strictly better than today's
// every-call-pays-a-scan baseline for any mapping that isn't itself
// repeatedly deleted from.
//
// The zero value is ready to use.
type EditIndex struct {
	keyPos     map[*yaml.Node]map[string]int // mapping node -> key -> its value's Content index
	anchorRefs map[string]int                // anchor name -> live reference count
	seededRefs bool                          // anchorRefs reflects the document's current state
}

func (ei *EditIndex) noteKeyAdded(m *yaml.Node, key string, vi int) {
	if ei == nil {
		return
	}
	if km := ei.keyPos[m]; km != nil {
		km[key] = vi
	}
}

// noteKeyRemoved drops mapping m's cached key index entirely — see
// EditIndex's doc comment for why removal isn't tracked incrementally.
func (ei *EditIndex) noteKeyRemoved(m *yaml.Node) {
	if ei == nil {
		return
	}
	delete(ei.keyPos, m)
}

func (ei *EditIndex) noteKeyRenamed(m *yaml.Node, oldKey, newKey string, vi int) {
	if ei == nil {
		return
	}
	if km := ei.keyPos[m]; km != nil {
		delete(km, oldKey)
		km[newKey] = vi
	}
}

// noteMappingReset drops cur's cached key index: Set's auto-vivification
// reuses cur's pointer identity but replaces its entire Content, so any
// cached positions for it are stale.
func (ei *EditIndex) noteMappingReset(cur *yaml.Node) {
	if ei == nil {
		return
	}
	delete(ei.keyPos, cur)
}

// noteSubtreeRemoved updates ei's anchor-reference counts for a subtree
// about to be discarded (replaced or deleted). A no-op until anchorAliased
// has actually seeded anchorRefs — nothing to keep in sync yet.
func (ei *EditIndex) noteSubtreeRemoved(n *yaml.Node) {
	if ei == nil || !ei.seededRefs || n == nil {
		return
	}
	countAnchorRefs(n, -1, ei.anchorRefs)
}

// noteSubtreeInserted is noteSubtreeRemoved's counterpart for a subtree
// being inserted — e.g. a freshly parsed value that itself contains an
// anchor/alias pair.
func (ei *EditIndex) noteSubtreeInserted(n *yaml.Node) {
	if ei == nil || !ei.seededRefs || n == nil {
		return
	}
	countAnchorRefs(n, 1, ei.anchorRefs)
}

// Set walks doc along segs and replaces the value found there with value.
//
// doc may be a DocumentNode or a bare value node. Missing intermediate mapping
// keys are created (as `jq '.a.b = x'` would); a missing list index is an
// error. Wildcards are rejected. Comments attached to a replaced value node are
// carried over to value when value does not set its own. Replacing a node
// whose YAML anchor (`&name`) is referenced elsewhere in the document (an
// alias or merge key) is an ErrAnchored error instead of silently leaving
// that alias dangling.
//
// ei caches state across a batch of calls against the same doc (see
// EditIndex); pass nil for a single, one-off edit.
func Set(doc *yaml.Node, segs []pathexpr.Segment, value *yaml.Node, ei *EditIndex) error {
	return set(doc, segs, value, ei, false)
}

// SetMustExist is Set with creation refused: a segment the document doesn't
// already have is a *KeyError instead of a key to create, which is what the
// other verbs have always done. Set's creating default is correct and matches
// `jq '.a.b = x'`, but it makes a typo'd path indistinguishable from an
// intentional new key — exit 0, no output, nothing to notice (#164). The
// error is the same type Delete/Rename/Append produce, so #163's available
// keys and "did you mean" come along without a second message.
//
// A separate function rather than an option, because the signature is what
// cmd passes to runValueEdit as a value.
func SetMustExist(doc *yaml.Node, segs []pathexpr.Segment, value *yaml.Node, ei *EditIndex) error {
	return set(doc, segs, value, ei, true)
}

// set is the walk both forms share. mustExist turns every point where Set
// would create something into a miss.
func set(doc *yaml.Node, segs []pathexpr.Segment, value *yaml.Node, ei *EditIndex, mustExist bool) error {
	if len(segs) == 0 {
		return fmt.Errorf("%w: refusing to replace the whole document", ErrUnsupported)
	}

	cur := doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			// Refused before the mapping is created, not after: with
			// mustExist a rejected edit has to leave the document exactly
			// as it was, and creating the mapping and only then failing on
			// the missing key left an empty one behind (#204). Same shape
			// as the isNullish check in setter.mapping, one level up.
			// Delete, Append and Rename report an empty document the same
			// way.
			if mustExist {
				return notResolved(errors.New("the document is empty"))
			}
			doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
		}
		cur = doc.Content[0]
	}

	s := setter{doc: doc, segs: segs, value: value, ei: ei, mustExist: mustExist}
	last := len(segs) - 1
	for i := range last {
		var err error
		if cur, err = s.descend(cur, i); err != nil {
			return err
		}
	}
	return s.assign(cur, last)
}

// setter is one set call's fixed inputs. Its two steps split set's walk by
// position: descend for every segment before the last, which may create a
// missing key as an empty mapping on the way down, and assign for the last,
// which writes value.
type setter struct {
	doc       *yaml.Node
	segs      []pathexpr.Segment
	value     *yaml.Node
	ei        *EditIndex
	mustExist bool
}

// descend returns the child of cur that segs[i] names, creating it as an
// empty mapping if it is a missing key.
func (s *setter) descend(cur *yaml.Node, i int) (*yaml.Node, error) {
	seg := s.segs[i]
	switch {
	case seg.Fans():
		return nil, s.fanErr(i)
	case seg.IsIndex:
		idx, err := seqIndex(s.segs, i, cur)
		if err != nil {
			return nil, err
		}
		return cur.Content[idx], nil
	}
	vi, err := s.mapping(cur, i)
	if err != nil {
		return nil, err
	}
	if vi >= 0 {
		return cur.Content[vi], nil
	}
	child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if err := s.addKey(cur, i, child); err != nil {
		return nil, err
	}
	return child, nil
}

// assign writes s.value at segs[i], the last segment, under cur.
func (s *setter) assign(cur *yaml.Node, i int) error {
	seg := s.segs[i]
	switch {
	case seg.Fans():
		return s.fanErr(i)
	case seg.IsIndex:
		idx, err := seqIndex(s.segs, i, cur)
		if err != nil {
			return err
		}
		return s.replace(cur, idx, i)
	}
	vi, err := s.mapping(cur, i)
	if err != nil {
		return err
	}
	if vi >= 0 {
		return s.replace(cur, vi, i)
	}
	if err := s.addKey(cur, i, s.value); err != nil {
		return err
	}
	s.ei.noteSubtreeInserted(s.value)
	return nil
}

func (s *setter) fanErr(i int) error {
	return fmt.Errorf("%w: %s: wildcards cannot be used with set", ErrUnsupported, atSeg(s.segs, i))
}

// mapping makes cur ready for the key segs[i] and looks the key up: the
// index of its value in cur.Content, or -1 when cur has no such key and one
// may be created. A null cur becomes an empty mapping first (as `jq '.a.b =
// x'` would), unless mustExist.
func (s *setter) mapping(cur *yaml.Node, i int) (int, error) {
	if isNullish(cur) {
		if s.mustExist {
			// Nil rather than an empty list: a null is not a mapping with no
			// keys in it, so there is nothing to offer. Checked ahead of the
			// reset below, which would change the tree and only then fail.
			return 0, &KeyError{Path: slices.Clone(s.segs[:i+1])}
		}
		if anchorAliased(s.ei, s.doc, cur.Anchor) {
			return 0, fmt.Errorf("%w: %s: anchor %q", ErrAnchored, atSeg(s.segs, i), cur.Anchor)
		}
		s.ei.noteMappingReset(cur)
		*cur = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	if err := expectMapping(s.segs, i, cur); err != nil {
		return 0, err
	}
	vi, err := lookupKey(s.ei, cur, s.segs, i)
	if err != nil {
		return 0, err
	}
	if vi < 0 && s.mustExist {
		return 0, noSuchKey(s.segs, i, cur)
	}
	return vi, nil
}

// addKey appends the key segs[i] to the mapping cur with val as its value.
func (s *setter) addKey(cur *yaml.Node, i int, val *yaml.Node) error {
	key := s.segs[i].Key
	// A new key overrides a merged one only under the same spelling: `"1"`
	// beside a merged `1.0` is a second key.
	if anchor, ok := mergedFrom(cur, answersTo(key), 0); ok {
		if _, same := mergedFrom(cur, writtenAs(key), 0); !same {
			return mergedKeyError(s.segs, i, anchor)
		}
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	cur.Content = append(cur.Content, keyNode, val)
	s.ei.noteKeyAdded(cur, key, len(cur.Content)-1)
	return nil
}

// replace puts s.value in place of cur.Content[vi], the node segs[i] reached.
func (s *setter) replace(cur *yaml.Node, vi, i int) error {
	old := cur.Content[vi]
	if anchorAliased(s.ei, s.doc, old.Anchor) {
		return fmt.Errorf("%w: %s: anchor %q", ErrAnchored, atSeg(s.segs, i), old.Anchor)
	}
	s.ei.noteSubtreeRemoved(old)
	s.ei.noteSubtreeInserted(s.value)
	cur.Content[vi] = carryComments(old, s.value)
	return nil
}

// seqIndex checks that cur is a sequence and resolves the index segs[i]
// names in it, counting a negative one from the end. Shared by set and
// resolve, so a list miss reads the same from every verb.
func seqIndex(segs []pathexpr.Segment, i int, cur *yaml.Node) (int, error) {
	if cur.Kind != yaml.SequenceNode {
		if err := aliasRemedy(segs, i, cur); err != nil {
			return 0, err
		}
		return 0, notResolved(fmt.Errorf("%s: expected a list, got %s", atSeg(segs, i), kindName(cur.Kind)))
	}
	idx := segs[i].Index
	if idx < 0 {
		idx += len(cur.Content)
	}
	if idx < 0 || idx >= len(cur.Content) {
		return 0, notResolved(fmt.Errorf("%s: index %d out of range (len %d)", atSeg(segs, i), segs[i].Index, len(cur.Content)))
	}
	return idx, nil
}

// expectMapping is seqIndex's kind check for a key segment: cur must be a
// mapping for segs[i] to look a key up in.
func expectMapping(segs []pathexpr.Segment, i int, cur *yaml.Node) error {
	if cur.Kind == yaml.MappingNode {
		return nil
	}
	if err := aliasRemedy(segs, i, cur); err != nil {
		return err
	}
	return notResolved(fmt.Errorf("%s: expected a mapping, got %s", atSeg(segs, i), kindName(cur.Kind)))
}

// position is where a path's final segment landed: the mapping or sequence
// holding it, the index of the *value* node in that container's Content, and
// — for a mapping — the key that reached it. A mapping stores its key at
// index-1, which is what lets a caller rename the key or splice out the pair.
type position struct {
	parent  *yaml.Node
	index   int
	isIndex bool
	key     string
}

// node is the node the path resolved to.
func (p position) node() *yaml.Node { return p.parent.Content[p.index] }

// resolve walks doc along segs and reports where the final segment landed.
//
// Delete, Append and Rename share it. They differ in what they do once a
// path resolves, not in how it resolves, and three copies of this walk meant
// the sequence and mapping kind checks, the negative-index normalization and
// the bounds message existed in triplicate, where a fix could land in one
// and miss the other two — Append's copy of the bounds check was the one no
// unit test reached (#210). TestResolutionFailsIdenticallyAcrossVerbs is the
// property this enforces.
//
// verb appears in the wildcard refusal, the one message here that names its
// caller.
//
// set is deliberately not a caller. It creates missing keys and vivifies
// nulls as it descends, so it resolves *and* mutates at every level rather
// than only at the last; sharing this would mean threading a create flag
// through every branch, which is the version of this change that reads worse
// than the duplication it removes.
func resolve(doc *yaml.Node, segs []pathexpr.Segment, ei *EditIndex, verb string) (position, error) {
	if len(segs) == 0 {
		// Unreachable from the three callers: each refuses the empty path
		// first, in its own words ("refusing to delete the whole
		// document"), which is why that check isn't here. Kept so a fourth
		// caller gets an error rather than a nil parent out of the zero
		// position.
		return position{}, fmt.Errorf("%w: the path is empty", ErrUnsupported)
	}

	cur := doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return position{}, notResolved(errors.New("the document is empty"))
		}
		cur = doc.Content[0]
	}

	var pos position
	for i, seg := range segs {
		last := i == len(segs)-1

		switch {
		case seg.Fans():
			return position{}, fmt.Errorf("%w: %s: wildcards cannot be used with %s", ErrUnsupported, atSeg(segs, i), verb)

		case seg.IsIndex:
			idx, err := seqIndex(segs, i, cur)
			if err != nil {
				return position{}, err
			}
			if last {
				pos = position{parent: cur, index: idx, isIndex: true}
			} else {
				cur = cur.Content[idx]
			}

		default: // map key
			if err := expectMapping(segs, i, cur); err != nil {
				return position{}, err
			}
			vi, err := lookupKey(ei, cur, segs, i)
			if err != nil {
				return position{}, err
			}
			if vi < 0 {
				return position{}, noSuchKey(segs, i, cur)
			}
			if last {
				pos = position{parent: cur, index: vi, key: seg.Key}
			} else {
				cur = cur.Content[vi]
			}
		}
	}
	return pos, nil
}

// Delete walks doc along segs and removes the mapping key or list element found
// at the final segment.
//
// doc may be a DocumentNode or a bare value node. Wildcards are rejected, as is
// the empty path. A segment that does not resolve (missing key, out-of-range
// index) is an error — Delete does not silently no-op. Comments attached to the
// removed node go away with it; comments on its siblings are untouched.
// Removing a node whose YAML anchor (`&name`) is referenced elsewhere in the
// document (an alias or merge key) is an ErrAnchored error instead of
// silently leaving that alias dangling.
//
// ei caches state across a batch of calls against the same doc (see
// EditIndex); pass nil for a single, one-off edit.
func Delete(doc *yaml.Node, segs []pathexpr.Segment, ei *EditIndex) error {
	if len(segs) == 0 {
		return fmt.Errorf("%w: refusing to delete the whole document", ErrUnsupported)
	}

	pos, err := resolve(doc, segs, ei, "delete")
	if err != nil {
		return err
	}

	old := pos.node()
	if anchorAliased(ei, doc, old.Anchor) {
		return fmt.Errorf("%w: %s: anchor %q", ErrAnchored, pathexpr.Format(segs), old.Anchor)
	}
	ei.noteSubtreeRemoved(old)
	if pos.isIndex {
		pos.parent.Content = append(pos.parent.Content[:pos.index], pos.parent.Content[pos.index+1:]...)
		return nil
	}
	ei.noteSubtreeRemoved(pos.parent.Content[pos.index-1]) // the key node too — rare, but it can itself be an alias
	ei.noteKeyRemoved(pos.parent)
	pos.parent.Content = append(pos.parent.Content[:pos.index-1], pos.parent.Content[pos.index+1:]...)
	return nil
}

// Append walks doc along segs to the node the path resolves to and adds value
// as its last element.
//
// The target must already exist and be a sequence — appending into a mapping or
// scalar, or through a missing key, is an error. Wildcards are rejected. The
// empty path names the document itself, the only way to append to a
// document whose root is already a sequence (an Ansible playbook, say) —
// unlike Set, Delete and Rename, which still refuse it: appending extends a
// sequence rather than replacing or removing anything, so it isn't the
// destructive or ambiguous operation an empty path is for those. Comments on
// the existing elements are untouched.
//
// ei caches state across a batch of calls against the same doc (see
// EditIndex); pass nil for a single, one-off edit.
func Append(doc *yaml.Node, segs []pathexpr.Segment, value *yaml.Node, ei *EditIndex) error {
	if len(segs) == 0 {
		root := doc
		if doc.Kind == yaml.DocumentNode {
			if len(doc.Content) == 0 {
				return notResolved(errors.New("the document is empty"))
			}
			root = doc.Content[0]
		}
		if root.Kind != yaml.SequenceNode {
			return fmt.Errorf("the document: expected a list to append to, got %s", kindName(root.Kind))
		}
		root.Content = append(root.Content, value)
		ei.noteSubtreeInserted(value)
		return nil
	}

	pos, err := resolve(doc, segs, ei, "append")
	if err != nil {
		return err
	}

	target := pos.node()
	if target.Kind != yaml.SequenceNode {
		return fmt.Errorf("%s: expected a list to append to, got %s", pathexpr.Format(segs), kindName(target.Kind))
	}
	target.Content = append(target.Content, value)
	ei.noteSubtreeInserted(value)
	return nil
}

// Rename walks doc along segs and renames the mapping key at the final
// segment to newKey, leaving its position, value, and comments untouched.
//
// The final segment must be a plain mapping key: a list index or a wildcard
// there is rejected, the same as Set and Delete. Renaming a key to its own
// name succeeds as a no-op. Renaming to a name another key already answers to
// is an error — Rename never silently clobbers another key.
//
// ei caches state across a batch of calls against the same doc (see
// EditIndex); pass nil for a single, one-off edit.
func Rename(doc *yaml.Node, segs []pathexpr.Segment, newKey string, ei *EditIndex) error {
	if !utf8.ValidString(newKey) {
		return fmt.Errorf("new key %q is not valid UTF-8", newKey)
	}
	if len(segs) == 0 {
		return fmt.Errorf("%w: refusing to rename the whole document", ErrUnsupported)
	}
	switch last := segs[len(segs)-1]; {
	case last.IsIndex:
		return fmt.Errorf("%w: %s: a list index cannot be renamed", ErrUnsupported, pathexpr.Format(segs))
	case last.Fans():
		return fmt.Errorf("%w: %s: wildcards cannot be used with rename", ErrUnsupported, pathexpr.Format(segs))
	}

	// The final segment is a mapping key: the switch above rejected an index
	// and a wildcard there, so pos.isIndex is false and pos.key is the key.
	pos, err := resolve(doc, segs, ei, "rename")
	if err != nil {
		return err
	}

	if newKey == pos.key {
		return nil
	}
	if vi := findValueIndex(ei, pos.parent, newKey); vi == ambiguousKey || (vi >= 0 && vi != pos.index) {
		return fmt.Errorf("%s: %q already exists", pathexpr.Format(segs), newKey)
	}
	keyNode := pos.parent.Content[pos.index-1]
	written, decoded := keyNames(keyNode)
	keyNode.Value = newKey
	if keyNode.Kind == yaml.ScalarNode {
		// The old key may have been tagged !!bool, !!int, etc. if it wasn't
		// quoted in the source (`true: x`). newKey is always taken as a
		// plain string, so the tag must be reset too, or the encoder emits
		// an explicit tag with a value that doesn't match it (e.g.
		// `!!bool renamed`), which then fails to decode at all.
		keyNode.Tag = "!!str"
	}
	if written != decoded {
		// The key held two names, and either may have made another key's
		// name ambiguous, which is more than one entry to put right.
		ei.noteKeyRemoved(pos.parent)
	} else {
		ei.noteKeyRenamed(pos.parent, pos.key, newKey, pos.index)
	}
	return nil
}

// ParseValue decodes a value string into a node suitable for Set. The string is
// parsed as YAML, so it may be a scalar ("8080", "true", "nginx:1.27"), a flow
// or block collection ("{a: 1}", "[1, 2]", "k:\n  v: 1"), or empty (-> null).
// When asString is true the value is taken verbatim as a !!str scalar.
//
// A value whose first non-space character is '#' is rejected rather than
// parsed: in YAML a '#' there always starts a comment, no matter what
// follows it, so there is no unquoted spelling of a literal string like
// "#ffffff" — silently parsing it as YAML would decode it to null instead
// of erroring, discarding the value entirely. asString, or quoting the
// value ("#ffffff"), says the '#' is meant literally.
func ParseValue(s string, asString bool) (*yaml.Node, error) {
	if asString {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}, nil
	}
	if strings.HasPrefix(strings.TrimSpace(s), "#") {
		return nil, fmt.Errorf("value %q starts with '#', which YAML always reads as a comment (so it would be silently discarded, not treated as text) — quote it or pass -s/--string for a literal value", s)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	return doc.Content[0], nil
}

// atSeg formats the path up through segs[i] (inclusive), for an error
// message. Called only from error branches — not unconditionally at the top
// of each loop iteration — so a long path costs nothing extra on the common,
// no-error case; formatting the whole prefix on every single iteration
// regardless of whether it's ever used made Set (which walks the full
// segment count even against a tiny document, since it auto-creates missing
// keys) quadratic in path length.
func atSeg(segs []pathexpr.Segment, i int) string {
	return pathexpr.Format(segs[:i+1])
}

// ambiguousKey is findValueIndex's answer for a name two keys answer to.
const ambiguousKey = -2

// findValueIndex returns the content index of the value of the key answering
// to key in mapping m (see keyNames), -1 if there is none, or ambiguousKey if
// two differently written keys do. Two keys written alike are not ambiguous,
// and the *last* occurrence wins — matching how yaml.v4 decodes into a Go map,
// and so how query.Run (and thus `get`) sees the mapping. A mapping should not
// have them, but editing the first occurrence would silently target a key that
// every reader treats as already shadowed.
//
// With ei non-nil, m's key->index mapping is built once and cached, so repeated
// lookups against the same mapping (a batch of ops from the same script, each
// touching a different sibling key) don't each pay a fresh scan.
func findValueIndex(ei *EditIndex, m *yaml.Node, key string) int {
	var km map[string]int
	if ei == nil {
		km = keyIndex(m)
	} else {
		km = ei.keyPos[m]
		if km == nil {
			km = keyIndex(m)
			if ei.keyPos == nil {
				ei.keyPos = make(map[*yaml.Node]map[string]int)
			}
			ei.keyPos[m] = km
		}
	}
	if vi, ok := km[key]; ok {
		return vi
	}
	return -1
}

func keyIndex(m *yaml.Node) map[string]int {
	km := make(map[string]int, len(m.Content)/2)
	add := func(name, written string, vi int) {
		if prev, ok := km[name]; ok {
			if prev == ambiguousKey {
				return
			}
			if other, _ := keyNames(m.Content[prev-1]); other != written {
				km[name] = ambiguousKey
				return
			}
		}
		km[name] = vi
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		written, decoded := keyNames(m.Content[i])
		add(written, written, i+1)
		if decoded != written {
			add(decoded, written, i+1)
		}
	}
	return km
}

// lookupKey is findValueIndex for a segment of a path being edited: it turns
// ambiguousKey into the refusal naming both keys.
func lookupKey(ei *EditIndex, m *yaml.Node, segs []pathexpr.Segment, i int) (int, error) {
	vi := findValueIndex(ei, m, segs[i].Key)
	if vi != ambiguousKey {
		return vi, nil
	}
	var keys []string
	match := answersTo(segs[i].Key)
	for j := 0; j+1 < len(m.Content); j += 2 {
		if match(m.Content[j]) {
			written, _ := keyNames(m.Content[j])
			keys = append(keys, fmt.Sprintf("%s (line %d)", written, m.Content[j].Line))
		}
	}
	return 0, fmt.Errorf("%w: %s: %s", ErrAmbiguousKey, atSeg(segs, i), strings.Join(keys, " and "))
}

func carryComments(old, next *yaml.Node) *yaml.Node {
	if next.HeadComment == "" {
		next.HeadComment = old.HeadComment
	}
	if next.LineComment == "" {
		next.LineComment = old.LineComment
	}
	if next.FootComment == "" {
		next.FootComment = old.FootComment
	}
	return next
}

// anchorAliased reports whether doc contains an alias or merge key node
// (Kind == yaml.AliasNode; a merge key's value is an alias too) whose Value
// names the given anchor. Called before Set/Delete would discard a node that
// carries that anchor, so an edit never leaves a dangling *alias behind.
//
// With ei non-nil, doc's full set of live anchor references is walked once
// (lazily, on first use) and kept as a reference count that Set/Delete/
// Append update incrementally as they insert or discard subtrees — see
// EditIndex's doc comment — instead of every call re-walking the whole
// document.
func anchorAliased(ei *EditIndex, doc *yaml.Node, anchor string) bool {
	if anchor == "" || doc == nil {
		return false
	}
	if ei == nil {
		return scanAnchorAliased(doc, anchor)
	}
	if !ei.seededRefs {
		if ei.anchorRefs == nil {
			ei.anchorRefs = make(map[string]int)
		}
		countAnchorRefs(doc, 1, ei.anchorRefs)
		ei.seededRefs = true
	}
	return ei.anchorRefs[anchor] > 0
}

// scanAnchorAliased is anchorAliased's uncached fallback: a full walk of doc.
func scanAnchorAliased(doc *yaml.Node, anchor string) bool {
	if doc.Kind == yaml.AliasNode && doc.Value == anchor {
		return true
	}
	for _, c := range doc.Content {
		if scanAnchorAliased(c, anchor) {
			return true
		}
	}
	return false
}

// countAnchorRefs walks n, adding delta to refs' count for every alias or
// merge-key node's target anchor name found within — delta=+1 records a
// subtree being inserted, -1 a subtree being discarded, so refs always
// reflects which anchors are currently referenced somewhere live in the
// document.
func countAnchorRefs(n *yaml.Node, delta int, refs map[string]int) {
	if n == nil {
		return
	}
	if n.Kind == yaml.AliasNode {
		refs[n.Value] += delta
	}
	for _, c := range n.Content {
		countAnchorRefs(c, delta, refs)
	}
}

func isNullish(n *yaml.Node) bool {
	return n.Kind == 0 || (n.Kind == yaml.ScalarNode && n.Tag == "!!null")
}

func kindName(k yaml.Kind) string {
	switch k {
	case yaml.DocumentNode:
		return "document"
	case yaml.SequenceNode:
		return "list"
	case yaml.MappingNode:
		return "mapping"
	case yaml.ScalarNode:
		return "scalar"
	case yaml.AliasNode:
		return "alias"
	default:
		return "empty"
	}
}
