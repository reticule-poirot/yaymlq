package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
	"github.com/reticule-poirot/yaymlq/internal/query"
	"github.com/reticule-poirot/yaymlq/internal/ymledit"
	"github.com/spf13/cobra"
)

// defaultMaxSuggestions caps how many keys a "path not found" error offers.
// A mapping with 500 keys would otherwise dump 500 keys into an error,
// which costs the caller more to read than the second query this is meant
// to save. 0 means no cap, the same sentinel --max-bytes uses.
const defaultMaxSuggestions = 10

// validateMaxSuggestions rejects a negative cap for the same reason
// readCapped rejects a negative --max-bytes: 0 already means "no cap", so a
// negative value is a mistake in whatever computed it, and silently reading
// it as unlimited would hide that. Checked up front, before any query runs,
// so it fails the same way whether or not the query would have missed.
func validateMaxSuggestions(n int) error {
	if n < 0 {
		return usageErr(fmt.Errorf("--max-suggestions must be >= 0 (0 = all of them), got %d", n))
	}
	return nil
}

// annotateNotFound adds to a *query.NotFoundError's message the recovery
// facts it carries: the nearest key when the miss looks like a typo,
// otherwise the keys that were there. Text mode only; -o json puts them in
// the object as data (writeJSONError).
//
// Anything but a key miss against a mapping is returned unchanged: an
// out-of-range index, a key into a list and a scalar in the way already say
// so.
func annotateNotFound(err error, maxKeys int) error {
	shown, all, target, ok := notFoundKeys(err, maxKeys)
	if !ok {
		return err
	}
	if len(all) == 0 {
		return fmt.Errorf("%w (the mapping has no keys)", err)
	}
	if s, found := nearest(target, all); found {
		return fmt.Errorf("%w (did you mean %s?)", err, keySuggestion(s))
	}
	detail := strings.Join(spellKeys(shown), ", ")
	if n := len(all) - len(shown); n > 0 {
		detail += fmt.Sprintf(", +%d more", n)
	}
	return fmt.Errorf("%w (available keys: %s)", err, detail)
}

// keySpelling renders a key the way a path expression names it, so a key a
// recovery message offers resolves when pasted (#241). It uses
// pathexpr.Format, so these messages, --paths and apply agree on what a key
// is called (#157, #158). Printed bare, a key named "" would vanish, `08`
// read as index 8, `a.b` as two segments and `my key` as two keys; %q emits
// escapes (\x01) a path rejects.
//
// Text mode only. Under -o json keys stay raw names, data a consumer must not
// have to unquote (writeJSONError).
func keySpelling(key string) string {
	return pathexpr.Format([]pathexpr.Segment{{Key: key}})
}

// keySuggestion is keySpelling for the single-key "did you mean" form, which
// is always quoted. The quotes delimit one key in running prose, where the
// list has commas to do that — and they cost nothing, since a quoted segment
// is valid for any key, not only one that needs it. Wrapping is safe exactly
// when the key did not need quoting: that rules out both quote characters and
// the backslash, so there is nothing inside left to escape.
//
// This keeps the output a reader already sees — `did you mean "test"?` — while
// replacing %q, whose Go escapes (\x01) a path expression rejects.
func keySuggestion(key string) string {
	s := keySpelling(key)
	if strings.HasPrefix(s, `"`) || strings.HasPrefix(s, `'`) {
		return s
	}
	return `"` + s + `"`
}

func spellKeys(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = keySpelling(k)
	}
	return out
}

// notFoundKeys pulls the recovery facts out of a not-found error: the keys to
// display (at most maxKeys, 0 for all), every key, and the key that missed,
// which a suggestion is measured against.
//
// shown and all are separate because the cap limits what is printed, not what
// is searched: searching only the shown keys would offer the closest of the
// first ten instead of the 29th key of 30.
//
// ok is true only for a key miss against a mapping, exactly when
// NotFoundError.Available is non-nil (an empty mapping included).
func notFoundKeys(err error, maxKeys int) (shown, all []string, target string, ok bool) {
	var trail []pathexpr.Segment
	// Two error types, one for each half of the CLI: query resolves a path
	// against decoded values for the read verbs, ymledit walks a *yaml.Node
	// tree for the editing ones. They deliberately don't share resolution
	// code, so handling both here is cheaper than a dependency between them
	// — and it is what keeps the phrasing, the cap and the near-match rule
	// identical whichever half failed.
	var nfe *query.NotFoundError
	var ke *ymledit.KeyError
	switch {
	case errors.As(err, &nfe):
		all, trail = nfe.Available, nfe.Path
	case errors.As(err, &ke):
		all, trail = ke.Available, ke.Path
	}
	if all == nil || len(trail) == 0 {
		return nil, nil, "", false
	}
	shown = all
	if maxKeys > 0 && len(all) > maxKeys {
		shown = all[:maxKeys]
	}
	return shown, all, trail[len(trail)-1].Key, true
}

// noteWildcardNoMatch tells the caller on stderr that a wildcard query found
// nothing.
//
// Zero matches is not an error: once a wildcard has matched, a branch missing
// the key is skipped, which is what makes `.services.*.image` return only the
// services that set one. But then zero matches in total, from a typo'd leaf
// or a wildcard at the wrong depth, would look like a document with none
// (#173). A note keeps stdout and the exit code as they are, like the --paths
// --all-docs note and warnIfSymlink; -e gives a machine-readable miss.
//
// Its one caller is readRun.finish, so every read verb words this the same.
func noteWildcardNoMatch(c *cobra.Command, expr string) {
	_, _ = fmt.Fprintf(c.ErrOrStderr(),
		"note: %s matched nothing; a wildcard that matches no branch is not an error (-e exits 1 instead)\n",
		expr)
}
