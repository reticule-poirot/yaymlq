package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
	"github.com/reticule-poirot/yaymlq/internal/query"
	"github.com/spf13/cobra"
)

type validateOptions struct {
	maxBytes int64
	require  []string
	docIdx   int
	allDocs  bool
	verbose  bool
}

// newValidateCommand builds the read-only `validate` verb: it doesn't walk a
// path or transform a value, so it doesn't go through newInspectCommand.
func newValidateCommand() *cobra.Command {
	opts := &validateOptions{maxBytes: defaultMaxBytes}

	cmd := &cobra.Command{
		Use:   "validate [file...]",
		Short: "Check that each input is well-formed YAML",
		Long: `validate parses every document in each file (or stdin, when no files are
given) and reports whether it is well-formed YAML. It checks syntax only —
no schema. All files given are checked, even after one fails; the exit
status is nonzero if any of them did.

A source with no documents — empty, or holding only comments and blank
lines — is well-formed YAML with nothing in it, so it passes. The verbs
that need a document to work on report having none instead, and exit 1.

--require <path> additionally asserts that a path resolves in at least one
document of each source (repeatable for more than one required path) — a
source that parses but is missing a required path is reported the same way
a parse failure is.

--all-docs makes --require strict: the path must resolve in every document
of a source, not just one. --doc N narrows it to a single document instead.
Both only scope --require; validate always parses the whole stream, so
neither weakens the syntax check.

-v/--verbose prints "<file>: ok" on stderr for each input that passes, beside
the "<file>: <error>" lines of the ones that fail.`,
		Example: `  yaymlq validate config.yaml
  yaymlq validate *.yaml
  yaymlq validate -v *.yaml
  yaymlq validate --require .image.tag --require .replicas deployment.yaml
  yaymlq validate --all-docs --require .metadata.name k8s.yaml
  cat config.yaml | yaymlq validate`,
		Args:         cobra.ArbitraryArgs,
		SilenceUsage: true,
		RunE: func(c *cobra.Command, args []string) error {
			return runValidate(c, opts, args)
		},
	}

	cmd.Flags().Int64Var(&opts.maxBytes, "max-bytes", opts.maxBytes, "max input bytes to buffer; 0 = unlimited (bounds input size, not peak memory)")
	cmd.Flags().StringArrayVar(&opts.require, "require", nil, "path that must resolve in at least one document of each input (repeatable)")
	cmd.Flags().IntVar(&opts.docIdx, "doc", 0, "check --require against this document only")
	cmd.Flags().BoolVar(&opts.allDocs, "all-docs", false, "require each --require path in every document, not just one")
	cmd.Flags().BoolVarP(&opts.verbose, "verbose", "v", false, `print "<file>: ok" on stderr for each input that passes`)
	return cmd
}

func runValidate(c *cobra.Command, opts *validateOptions, args []string) error {
	// Parse every --require expression before opening any input. A malformed
	// expression is a bad argument, not a validation failure of the document:
	// it can never resolve against anything, so reporting it per-source as a
	// missing path (exit 1) points the reader at their YAML instead of at
	// their command line. pathErr gives it the same exit 3 every other
	// command returns for the same expression.
	// --doc/--all-docs only scope --require; validate parses the whole stream
	// either way. Accepting them without it would be a flag that silently
	// does nothing — the shape of #118.
	scoped := c.Flags().Changed("doc")
	if (scoped || opts.allDocs) && len(opts.require) == 0 {
		return usageErr(errors.New("--doc and --all-docs only scope --require; pass --require, or drop them"))
	}
	if err := validateDocSelection(c, opts.docIdx, opts.allDocs); err != nil {
		return err
	}
	for _, expr := range opts.require {
		if _, err := pathexpr.Parse(expr); err != nil {
			return pathErr(err)
		}
	}

	req := requirement{paths: opts.require, scoped: scoped, doc: opts.docIdx, allDocs: opts.allDocs}

	sources := args
	if len(sources) == 0 {
		sources = []string{"-"}
	}

	failed := false
	for i := range sources {
		name := sources[i]
		input := c.InOrStdin()
		var file *os.File
		if name == "-" {
			if err := refuseInteractiveStdin(c); err != nil {
				return err
			}
		}
		if name != "-" {
			var err error
			file, err = os.Open(sources[i])
			if err != nil {
				failed = true
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "%s: %v\n", name, err)
				continue
			}
			input = file
		}

		label := name
		if label == "-" {
			label = "stdin"
		}
		err := validateStream(input, c.ErrOrStderr(), label, opts.maxBytes, req)
		if file != nil {
			_ = file.Close()
		}
		switch {
		case err != nil:
			failed = true
			_, _ = fmt.Fprintf(c.ErrOrStderr(), "%s: %v\n", label, err)
		case opts.verbose:
			_, _ = fmt.Fprintf(c.ErrOrStderr(), "%s: ok\n", label)
		}
	}

	if failed {
		return silentExit{code: 1}
	}
	return nil
}

// requirement is the --require check: the paths, and which documents of a
// source they must resolve in. scoped means --doc was given, so doc is
// meaningful even when it is 0.
type requirement struct {
	paths   []string
	scoped  bool
	doc     int
	allDocs bool
}

// validateStream reads and parses one input — the whole stream, not just one
// document — then, if req has paths, confirms they resolve as req asks.
func validateStream(input io.Reader, stderr io.Writer, label string, maxBytes int64, req requirement) error {
	data, err := readCapped(input, maxBytes)
	if err != nil {
		return err
	}
	docs, _, err := decodeDocs(data, 0, true)
	if err != nil {
		return err
	}
	noteNewerYAML(stderr, label+": ", data)
	// A stream with no documents — empty, or only comments and blank lines —
	// is well-formed YAML with nothing in it. validate checks syntax, and
	// there is no syntax here to fault, so it passes (#209). A --require
	// path still can't be satisfied by a document that isn't there, which
	// checkRequired handles.
	return checkRequired(docs, req)
}

// checkRequired reports an error naming every path in req that failed to
// resolve, in the document --doc names, in every document under --all-docs,
// or by default in any one. A query error (wrong type, index out of range)
// counts as not found, as with -e and --default.
//
// An out-of-range --doc is this source failing, not a usage error: validate
// reports per source, and a file with fewer documents is a fact about it.
func checkRequired(docs []any, req requirement) error {
	if req.scoped && (req.doc < 0 || req.doc >= len(docs)) {
		return fmt.Errorf("document %d out of range (%d documents)", req.doc, len(docs))
	}
	// No documents satisfies no requirement. Reported here rather than left
	// to the loops below, where --all-docs' "every document has it" is
	// vacuously true over zero documents and would pass where the laxer
	// default fails (#209).
	if len(docs) == 0 {
		if len(req.paths) == 0 {
			return nil
		}
		return fmt.Errorf("missing required path(s): %s", strings.Join(req.paths, ", "))
	}

	resolves := func(doc any, expr string) bool {
		results, err := query.Run(doc, expr)
		// A spelling two keys share is refused as a read, but the path is there.
		return errors.Is(err, query.ErrAmbiguousKey) || (err == nil && len(results) > 0)
	}

	var missing []string
	for _, expr := range req.paths {
		var ok bool
		switch {
		case req.scoped:
			ok = resolves(docs[req.doc], expr)
		case req.allDocs:
			ok = true
			for _, doc := range docs {
				if !resolves(doc, expr) {
					ok = false
					break
				}
			}
		default:
			for _, doc := range docs {
				if resolves(doc, expr) {
					ok = true
					break
				}
			}
		}
		if !ok {
			missing = append(missing, expr)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	list := strings.Join(missing, ", ")
	switch {
	case req.scoped:
		return fmt.Errorf("missing required path(s) in document %d: %s", req.doc, list)
	case req.allDocs:
		return fmt.Errorf("required path(s) missing from at least one document: %s", list)
	default:
		return fmt.Errorf("missing required path(s): %s", list)
	}
}
