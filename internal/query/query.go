// Package query resolves path expressions against decoded YAML values.
package query

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
)

// ErrNotFound is returned when a non-wildcard path segment does not resolve.
var ErrNotFound = errors.New("path not found")

// ErrAmbiguousKey is returned when a segment spells two keys of one mapping,
// such as the int 1 and the float 1.0. Both keys are there, so this carries no
// ErrNotFound: --all-docs and --default must not answer it as a miss.
//
// ymledit.ErrAmbiguousKey is the edit side's counterpart, with the same
// message but a wider rule. Here a key's only spelling is its decoded value's
// pathexpr.KeyText; an edit also matches a key as written. They stay separate
// sentinels because the two halves share no resolution code (see
// cmd/leniency.go), which is also why ErrNotFound and ymledit.ErrNotResolved
// are separate.
var ErrAmbiguousKey = errors.New("path names more than one key")

// NotFoundError carries the segment trail Run had resolved so far alongside
// ErrNotFound, for a caller that wants it structured instead of re-parsing
// Error()'s text — e.g. cmd's -o json error output. Path is the trail up to
// (and including) the segment that failed to resolve.
//
// Available lists the keys of the mapping the lookup missed, sorted, so a
// caller can tell the user what was there instead of making them run a
// second query to find out. It is set only when a key lookup against a
// mapping failed: an out-of-range index, a key into a list, or a scalar in
// the way all already say so in the message, and a key list there would be
// noise. It is never truncated — the caller decides what fits its output.
type NotFoundError struct {
	Path      []pathexpr.Segment
	Available []string
	err       error
}

func (e *NotFoundError) Error() string { return e.err.Error() }
func (e *NotFoundError) Unwrap() error { return e.err }

func notFoundf(trail []pathexpr.Segment, format string, args ...any) error {
	return &NotFoundError{Path: trail, err: fmt.Errorf(format, args...)}
}

// notFoundKeyf is notFoundf for the one case that can offer the caller a way
// out: a key that wasn't in a mapping whose other keys are right here.
func notFoundKeyf(trail []pathexpr.Segment, available []string, format string, args ...any) error {
	return &NotFoundError{Path: trail, Available: available, err: fmt.Errorf(format, args...)}
}

// Run walks doc following the given path expression and returns every value it
// resolves to.
//
// doc is expected to be the result of unmarshalling YAML into an `any`
// (map[string]any, []any, and scalars).
//
// A path without wildcards yields exactly one value, or ErrNotFound. A path
// containing a wildcard (`*`, `[]`, `[*]`) or a recursive descent (`**`)
// yields zero or more values in document order (map keys sorted); once one
// has matched, missing keys or out-of-range indices on individual branches
// are skipped rather than reported as errors.
//
// `**` matches at the node it is applied to as well as every node beneath it,
// so `**.x` finds everything `.x` finds and more, and a match nested inside
// another match is reported in its own right.
func Run(doc any, expr string) ([]any, error) {
	matches, err := run(doc, expr, false)
	if err != nil || matches == nil {
		return nil, err
	}
	out := make([]any, len(matches))
	for i, m := range matches {
		out[i] = m.Value
	}
	return out, nil
}

// Match is one resolved value together with the concrete path that reached
// it — every wildcard replaced by the key or index it actually matched.
type Match struct {
	Path  []pathexpr.Segment
	Value any
}

// RunMatches is Run, but each result carries its resolved path as well as
// its value. That is what turns a wildcard query into something `apply` can
// consume: the values alone say what matched, never where.
//
// Same resolution rules and same error contract as Run. Each Path is a copy,
// not a view into walk's working trail (see extend).
func RunMatches(doc any, expr string) ([]Match, error) {
	return run(doc, expr, true)
}

func run(doc any, expr string, keepPath bool) ([]Match, error) {
	segs, err := pathexpr.Parse(expr)
	if err != nil {
		return nil, err
	}
	w := walker{keepPath: keepPath}
	if err := w.walk(doc, segs, nil, false); err != nil {
		return nil, err
	}
	return w.out, nil
}

// walker holds what stays fixed for one Run: whether matches keep their
// paths, and the matches found so far. What changes per step — the node, the
// segments left, the trail and leniency — travels as arguments.
//
// lenient is per-step rather than a walker field because it flips partway
// down: once a fan-out segment (`*`, `**`) has been crossed, a branch that
// doesn't resolve is skipped instead of failing the whole query.
type walker struct {
	keepPath bool
	out      []Match
}

func (w *walker) walk(cur any, segs, trail []pathexpr.Segment, lenient bool) error {
	if len(segs) == 0 {
		m := Match{Value: cur}
		if w.keepPath {
			// Copied, not referenced: trail's backing array is reused by
			// the siblings walked after this one (see extend).
			m.Path = slices.Clone(trail)
		}
		w.out = append(w.out, m)
		return nil
	}

	seg := segs[0]
	switch {
	case seg.IsDescend:
		return w.descend(cur, segs, trail)
	case seg.IsWildcard:
		return w.wildcard(cur, segs[1:], trail, lenient)
	case seg.IsIndex:
		return w.index(cur, segs, trail, lenient)
	default:
		return w.key(cur, segs, trail, lenient)
	}
}

// descend handles a `**` at segs[0].
func (w *walker) descend(cur any, segs, trail []pathexpr.Segment) error {
	// `**` matches at the current node as well as beneath it, so `**.x`
	// is a strict superset of `.x` — the reading a caller expects, and
	// the one that states as a property a test can assert (#174).
	if err := w.walk(cur, segs[1:], trail, true); err != nil {
		return err
	}
	// Then the same descent at every child, in the order a single-level
	// wildcard already uses: document order, mappings sorted by key. The
	// current node is handled before its children, so a shallower match
	// is reported before a deeper one.
	//
	// Children are walked with segs rather than segs[1:] — that is what
	// makes this recursive — and a node that just matched is descended
	// into anyway, since an `x` nested inside a matched `x` is a
	// distinct result at a different depth, not a duplicate.
	//
	// The recursion is unbounded by design and still terminates: yaml.v4
	// refuses a self-referential anchor while parsing ("anchor 'x' value
	// contains itself"), so a decoded document is always a finite tree
	// and never a cyclic graph. TestDescendCannotHangOnACyclicAlias in
	// cmd pins that, since this walk's safety rests on it.
	//
	// A scalar has nothing beneath it (children returns ok == false),
	// which is zero matches rather than an error — descent fans out, so
	// it follows the wildcard contract.
	childSegs, childVals, _ := children(cur)
	for i, cseg := range childSegs {
		if err := w.walk(childVals[i], segs, extend(trail, cseg), true); err != nil {
			return err
		}
	}
	return nil
}

// wildcard handles a `*` (or `[]`, `[*]`); rest is the path after it.
func (w *walker) wildcard(cur any, rest, trail []pathexpr.Segment, lenient bool) error {
	childSegs, childVals, ok := children(cur)
	if !ok {
		if lenient {
			return nil
		}
		return notFoundf(trail, "%w: %s: cannot wildcard over %s", ErrNotFound, pathexpr.Format(trail), kindName(cur))
	}
	for i, cseg := range childSegs {
		if err := w.walk(childVals[i], rest, extend(trail, cseg), true); err != nil {
			return err
		}
	}
	return nil
}

// index handles a list index at segs[0].
func (w *walker) index(cur any, segs, trail []pathexpr.Segment, lenient bool) error {
	seg := segs[0]
	here := extend(trail, seg)
	list, ok := cur.([]any)
	if !ok {
		if lenient {
			return nil
		}
		return notFoundf(here, "%w: %s: expected a list, got %s", ErrNotFound, pathexpr.Format(here), kindName(cur))
	}
	idx := seg.Index
	if idx < 0 {
		idx += len(list)
	}
	if idx < 0 || idx >= len(list) {
		if lenient {
			return nil
		}
		return notFoundf(here, "%w: %s: index %d out of range (len %d)", ErrNotFound, pathexpr.Format(here), seg.Index, len(list))
	}
	return w.walk(list[idx], segs[1:], here, lenient)
}

// key handles a mapping key at segs[0].
func (w *walker) key(cur any, segs, trail []pathexpr.Segment, lenient bool) error {
	seg := segs[0]
	here := extend(trail, seg)
	switch m := cur.(type) {
	case map[string]any:
		v, ok := m[seg.Key]
		if !ok {
			if lenient {
				return nil
			}
			return notFoundKeyf(here, sortedKeys(m), "%w: %s", ErrNotFound, pathexpr.Format(here))
		}
		return w.walk(v, segs[1:], here, lenient)
	case map[any]any:
		v, hits := lookupStringForm(m, seg.Key)
		if hits > 1 {
			return fmt.Errorf("%w: %s", ErrAmbiguousKey, pathexpr.Format(here))
		}
		if hits == 1 {
			return w.walk(v, segs[1:], here, lenient)
		}
		if lenient {
			return nil
		}
		return notFoundKeyf(here, stringFormKeys(m), "%w: %s", ErrNotFound, pathexpr.Format(here))
	default:
		if lenient {
			return nil
		}
		return notFoundf(here, "%w: %s: expected a mapping, got %s", ErrNotFound, pathexpr.Format(here), kindName(cur))
	}
}

// lookupStringForm finds key in a mapping with non-string keys by each key's
// string form, since a path segment's key is always a string (path
// expressions have no syntax for a typed key). Two keys can share that form,
// and then neither is the one the path meant: hits reports how many matched,
// and v is meaningful only when hits == 1.
func lookupStringForm(m map[any]any, key string) (v any, hits int) {
	for k, val := range m {
		if KeyText(k) == key {
			v = val
			hits++
		}
	}
	return v, hits
}

// kindName names a decoded value the way the editing half names a node, so
// "expected a mapping, got scalar" reads the same whether a read or an edit
// produced it — ymledit.kindName is the other half, and a null is a scalar
// node there too. #203 was this printing the Go type instead: "expected a
// list, got map[interface {}]interface {}".
//
// The `type` verb's vocabulary (object/array/string/...) is deliberately a
// different one: that is documented output in JSON's terms, not a message
// about what was standing in the way.
func kindName(v any) string {
	switch v.(type) {
	case map[string]any, map[any]any:
		return "mapping"
	case []any:
		return "list"
	default:
		// Every yaml.v4 scalar lands here: string, int, float, bool, nil,
		// time.Time.
		return "scalar"
	}
}

// KeyText is pathexpr.KeyText, for callers rendering what this package returned.
func KeyText(k any) string { return pathexpr.KeyText(k) }

// children returns cur's immediate children in the deterministic order a
// wildcard visits them — sorted keys for a mapping, index order for a
// list — as the path segment each one is reached by, alongside its value.
// ok is false only for a scalar, which has no children at all; an empty
// collection has ok == true and zero of them. The two fan-out segments
// (`*` and `**`) tell those apart by whether ok is false: `*` over a scalar
// is an error, `**` beneath one is simply nothing further to match.
func children(cur any) (segs []pathexpr.Segment, vals []any, ok bool) {
	switch c := cur.(type) {
	case map[string]any:
		keys := sortedKeys(c)
		segs = make([]pathexpr.Segment, len(keys))
		vals = make([]any, len(keys))
		for i, k := range keys {
			segs[i] = pathexpr.Segment{Key: k}
			vals[i] = c[k]
		}
	case map[any]any:
		entries := SortedAnyEntries(c)
		segs = make([]pathexpr.Segment, len(entries))
		vals = make([]any, len(entries))
		for i, e := range entries {
			segs[i] = pathexpr.Segment{Key: KeyText(e.Key)}
			vals[i] = e.Val
		}
	case []any:
		segs = make([]pathexpr.Segment, len(c))
		vals = make([]any, len(c))
		for i, v := range c {
			segs[i] = pathexpr.Segment{Index: i, IsIndex: true}
			vals[i] = v
		}
	default:
		return nil, nil, false
	}
	return segs, vals, true
}

// sortedKeys returns m's keys in sorted order, for NotFoundError.Available.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// stringFormKeys is sortedKeys for a mapping with non-string keys: each key
// in the string form a path expression uses to address it, which is what the
// caller would have to type to reach it. A form two keys share is listed once.
func stringFormKeys(m map[any]any) []string {
	keys := make([]string, 0, len(m))
	for _, e := range SortedAnyEntries(m) {
		keys = append(keys, KeyText(e.Key))
	}
	return slices.Compact(keys)
}

// AnyEntry is one key and value of a map[any]any.
type AnyEntry struct {
	Key, Val any
}

// SortedAnyEntries returns m's entries in the same deterministic order a
// wildcard over a map[string]any uses (sorted), but keyed by each key's string
// form — m's keys are typed (int, bool, nil, ...), not necessarily strings. Two
// keys can share that form (the int 1 and the float 1.0), so their type breaks
// the tie, and two NaN keys share both, so their values break that one.
//
// Values come with the keys because a NaN key can't look its value back up: it
// never equals itself, so m[k] is nil (#383).
func SortedAnyEntries(m map[any]any) []AnyEntry {
	entries := make([]AnyEntry, 0, len(m))
	for k, v := range m {
		entries = append(entries, AnyEntry{k, v})
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if ta, tb := KeyText(a.Key), KeyText(b.Key); ta != tb {
			return ta < tb
		}
		if ta, tb := fmt.Sprintf("%T", a.Key), fmt.Sprintf("%T", b.Key); ta != tb {
			return ta < tb
		}
		return fmt.Sprintf("%#v", a.Val) < fmt.Sprintf("%#v", b.Val)
	})
	return entries
}

// extend returns trail with s appended, reusing trail's spare capacity via a
// plain append instead of always copying to a fresh array.
//
// That's safe specifically because walker.walk is single-threaded and, on
// the first error any subtree produces, returns immediately without visiting
// any further siblings (every wildcard/map/list loop above is `if err :=
// w.walk(...); err != nil { return err }` — no continue past a failure). So a
// *NotFoundError's Path, once constructed, is never appended to afterward:
// nothing is still running that could grow into (and so overwrite) the
// same backing array. Below that error, deeper recursion is depth-first —
// one sibling's whole subtree completes (or errors, which unwinds
// everything above it) before the next sibling's extend runs — so a later
// sibling only ever overwrites positions an earlier, already-finished
// sibling no longer needs.
//
// RunMatches, which does keep a path past the walk, copies it out at the
// moment of the match rather than relying on the trail staying put.
//
// Cuts extend from O(depth) per call — O(depth²) total over a deep walk,
// amplified further by wildcard fan-out — down to amortized O(1).
func extend(trail []pathexpr.Segment, s pathexpr.Segment) []pathexpr.Segment {
	return append(trail, s)
}
