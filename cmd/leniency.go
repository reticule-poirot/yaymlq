package cmd

import (
	"errors"
	"fmt"

	"github.com/reticule-poirot/yaymlq/internal/query"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// docMisses applies the one leniency rule both halves of the tool share to a
// run over the documents --doc or --all-docs selected: a document the path
// doesn't resolve in is skipped, the run fails only if nothing matched, and
// the failure reported is the *first* miss, so its available keys and "did you
// mean" (#137) survive rather than the last document's (#170, #175). Reads and
// edits share this one copy (#212).
//
// This is what makes --all-docs a selector everywhere. The strict "every
// document has it" reading exists only in validate --require PATH --all-docs.
// A creating verb has nothing to skip, so set --all-docs and apply's set ops
// land the path in every document; --must-exist is their selector form.
//
// Errors about the edit rather than the document (ErrUnsupported,
// ErrAnchored, ErrMergedKey, ErrAmbiguousKey) are not notResolved, so neither
// --all-docs nor --default swallows them.
//
// notResolved is the caller's "didn't resolve here" sentinel: query.ErrNotFound
// for a read, ymledit.ErrNotResolved for an edit. It is a field because the
// two halves share no resolution code and must not import each other.
//
// lenient is false when a miss fails the run outright, and it is the caller's
// to decide. Reads set it to soft || --all-docs (readMisses), since -e, -q and
// --default each expect a miss; an edit is lenient over whichever documents it
// was given.
type docMisses struct {
	lenient     bool
	notResolved error

	// matched is read directly by the callers, which decide what "nothing
	// matched" means for them: exit 1 under -e/-q, a wildcard note
	// otherwise.
	matched bool
	first   error
}

// hit records that a document produced a result, which is what keeps the run
// from failing once every target has been visited.
func (m *docMisses) hit() { m.matched = true }

// miss classifies a per-document failure: err when the run has to fail on
// it, nil when the document is skipped. Callers wrap a returned error their
// own way: reads with pathErr, edits through applyEdit's annotateNotFound.
//
// An error that isn't notResolved always fails the run. ErrUnsupported and
// ErrAnchored are true of every document, so skipping each and then
// reporting "nothing matched" would name the wrong problem.
func (m *docMisses) miss(err error) error {
	if !m.lenient || !errors.Is(err, m.notResolved) {
		return err
	}
	if m.first == nil {
		m.first = err
	}
	return nil
}

// unresolved returns the failure to end the run with — the first miss, when
// no document matched at all — or nil.
//
// Nothing matched and nothing failed to resolve either is not a failure here.
// The only way that happens is a wildcard whose branches all came up empty,
// since a concrete path either resolves or errors, and each caller reports
// that its own way (noteWildcardNoMatch, #173).
func (m *docMisses) unresolved() error {
	if m.matched {
		return nil
	}
	return m.first
}

// missPolicy is what a read verb does about a path that doesn't resolve,
// settled from the three flags that say a miss is expected: -e and -q report
// one as an exit code instead of a message, --default names the answer to
// print in its place. All four read verbs offer all three (#213).
type missPolicy struct {
	// soft is any of the three: the user said a miss was expected, so it is
	// not reported as a failure.
	soft bool
	// hasDefault distinguishes --default "" — a legitimate empty string to
	// print — from --default never given.
	hasDefault bool
	// value is the parsed --default, meaningful only when hasDefault.
	value any
}

// resolveMissPolicy reads the three flags and parses --default as YAML, so a
// default can be a list or mapping. An unparseable one is a usage error.
//
// --default with -q is refused (#227): a default counts as a match (#208),
// so with output suppressed the pair always exits 0, and
// `-q --default false .feature.enabled` is a check that can never fail.
// -e --default also always exits 0 but prints, so the caller has the value.
// The refusal comes before parsing, since no value can fix it.
func resolveMissPolicy(c *cobra.Command, o readOpts) (missPolicy, error) {
	p := missPolicy{hasDefault: c.Flags().Changed("default")}
	if p.hasDefault && o.quiet {
		return missPolicy{}, usageErr(fmt.Errorf("--default cannot be combined with -q/--quiet: a default is only useful if it is printed"))
	}
	if o.asString && !p.hasDefault {
		return missPolicy{}, usageErr(fmt.Errorf("-s/--string requires --default; on a read verb there is no other value to take literally"))
	}
	p.soft = p.hasDefault || o.exitStatus || o.quiet
	if p.hasDefault {
		if o.asString {
			// Not parsed at all, so nothing here can fail: -s is the answer
			// to a default that YAML reads as something other than its text,
			// `*` and `:` included (#232).
			p.value = o.defValue
			return p, nil
		}
		v, err := decodeDefaultValue(o.defValue)
		if err != nil {
			return missPolicy{}, usageErr(fmt.Errorf("parsing --default value: %w", err))
		}
		p.value = v
	}
	return p, nil
}

// decodeDefaultValue parses s as a single YAML value, the way --default
// does. Routed through the same node decode and retagTimestamps as
// decodeDocs, rather than yaml.Unmarshal straight into an `any`, so a
// date-shaped default (`--default 2024-06-01`) reads back as the text given
// instead of an expanded instant (#321).
func decodeDefaultValue(s string) (any, error) {
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(s), &n); err != nil {
		return nil, err
	}
	retagForRead(&n)
	var v any
	if err := decodeNode(&n, &v); err != nil {
		return nil, err
	}
	if err := rejectEqualKeys(&n); err != nil {
		return nil, err
	}
	if retagTimestamps(&n) {
		v = nil
		if err := decodeNode(&n, &v); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// readMisses is the read side's docMisses. A per-document miss is tolerated
// either because the user opted into softness, or because they asked for the
// whole stream: --all-docs selects documents rather than asserting every one
// matches (#175). Either way the run still fails if *nothing* matched.
func readMisses(p missPolicy, o readOpts) docMisses {
	return docMisses{lenient: p.soft || o.allDocs, notResolved: query.ErrNotFound}
}
