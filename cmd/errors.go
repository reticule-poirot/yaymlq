package cmd

import (
	"errors"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
	"github.com/spf13/cobra"
)

// classifiedError tags an error with the exit code its class maps to without
// changing what it prints: Error() delegates to the wrapped error.
//
// An unclassified error, including a path that doesn't resolve in
// internal/query or internal/ymledit, keeps exit 1, the code -e/-q use for
// "no match": the path didn't give what was asked, rather than a bad
// invocation, a broken document or failed I/O.
type classifiedError struct {
	code int
	err  error
}

func (c *classifiedError) Error() string { return c.err.Error() }
func (c *classifiedError) Unwrap() error { return c.err }

// parseErr marks err as exit code 2: the input YAML itself didn't parse.
func parseErr(err error) error { return classify(2, err) }

// usageErr marks err as exit code 3: a bad flag, argument count, path
// expression, or value the user gave couldn't be understood.
func usageErr(err error) error { return classify(3, err) }

// ioErr marks err as exit code 4: reading or writing a file or stream failed.
func ioErr(err error) error { return classify(4, err) }

func classify(code int, err error) error {
	if err == nil {
		return nil
	}
	return &classifiedError{code, err}
}

// codeFor maps a non-nil, non-silentExit error to its exit code: whatever
// class it was tagged with (parseErr/usageErr/ioErr), or the default 1 —
// the same family as -e/-q's deliberate "no match" — for anything left
// unclassified. Shared by exitCode (execute.go) and writeJSONError
// (jsonerr.go) so both use exactly the same mapping.
func codeFor(err error) int {
	var ce *classifiedError
	if errors.As(err, &ce) {
		return ce.code
	}
	return 1
}

// pathErr classifies a pathexpr.Parse or query.Run error: a malformed path
// *expression* (unterminated bracket/quote, bad index, invalid UTF-8) is a
// usage error, since it's the caller's argument that's broken. Anything
// else — query.ErrNotFound and its wrong-type/out-of-range siblings —
// passes through unclassified, into the same family as a deliberate
// -e/-q "no match".
func pathErr(err error) error {
	var se *pathexpr.SyntaxError
	if errors.As(err, &se) {
		return usageErr(err)
	}
	return err
}

// usageArgs wraps a cobra positional-arg validator so a count mismatch is
// classified as a usage error (exit 3) instead of falling through as an
// ordinary, unclassified command error.
func usageArgs(validate cobra.PositionalArgs) cobra.PositionalArgs {
	return func(c *cobra.Command, args []string) error {
		if err := validate(c, args); err != nil {
			return usageErr(err)
		}
		return nil
	}
}
