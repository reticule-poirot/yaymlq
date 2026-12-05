// Package cmd wires up the yaymlq command-line interface.
package cmd

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
	"github.com/reticule-poirot/yaymlq/internal/query"
	"github.com/spf13/cobra"
)

// version is overridden at build time via -ldflags.
var version = "dev"

// options is get's flag set: the shared read flags, and nothing of its own
// left since #213 moved -e/-q/--default into readOpts for all four read
// verbs.
type options struct {
	readOpts
}

// NewRootCommand builds the root cobra command.
func NewRootCommand() *cobra.Command {
	opts := &options{readOpts{output: "yaml", docIdx: 0, maxBytes: defaultMaxBytes, maxSugg: defaultMaxSuggestions}}

	cmd := &cobra.Command{
		Use:   "yaymlq [flags] <path> [file...]",
		Short: "Yet Another YAML Query — extract values from YAML by path",
		Long: strings.TrimSpace(`
yaymlq reads a YAML document from a file or stdin and prints the value at the
given path expression.

Input is read to EOF before any output is produced, so a pipe that stays open
produces nothing: yaymlq queries a document, it does not follow a stream.

Path syntax:
  .a.b.c       map keys (leading dot optional)
  a[0].b       slice index
  a.0.b        bare numeric segment is a slice index
  "1", "null"  a non-string key (1:, null:) by its text; bare 1 is an index
  a[-1]        negative index counts from the end
  a.*.b        wildcard: every value of a mapping or list (may match many)
  a[].b, a[*]  wildcard, jq-style
  **.b         recursive descent: b at any depth, this level included
  a.**.b       the same, anywhere under a
  a.**         a and every node beneath it
  "a.b".c      quoted segment with a literal dot
  "a\nb"       inside quotes, \ escapes: \\ \" \' \n \t \r
  (empty), .   the whole document
`),
		Example: strings.Trim(`
  yaymlq '.services.web.image' docker-compose.yml
  cat config.yaml | yaymlq metadata.labels
  yaymlq -o json '.items[0]' list.yaml
  yaymlq -e '.optional.flag' cfg.yaml && echo present
  yaymlq --paths '.jobs.*.steps[*].with.go-version' ci.yml
`, "\n"),
		Args:          rootArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				_ = c.Help()
				return silentExit{code: 1}
			}
			return commandHint(c, handleErr(c, run(c, opts, args), opts.output, opts.maxSugg), args[0])
		},
	}
	// Inherited by every subcommand that doesn't set its own (none do), so
	// a bad flag anywhere in the tree — unknown flag, wrong value type —
	// is classified as a usage error (exit 3) instead of falling through
	// unclassified.
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return usageErr(err)
	})

	bindReadFlags(cmd, &opts.readOpts, "value (parsed as YAML) to print when the path has no match; counts as a match, so -e still exits 0; not valid with -q")
	cmd.Flags().BoolVar(&opts.paths, "paths", false, "print each match's resolved path instead of its value, for feeding back into apply; implies -o raw")

	cmd.AddCommand(newValidateCommand())
	cmd.AddCommand(newSetCommand())
	cmd.AddCommand(newAppendCommand())
	cmd.AddCommand(newDeleteCommand())
	cmd.AddCommand(newRenameCommand())
	cmd.AddCommand(newApplyCommand())
	cmd.AddCommand(newInspectCommand(
		"keys <path> [file...]",
		"List the keys of a mapping, or the indices of a list, at a path",
		"keys prints one key per line, sorted (the same order wildcards use), or\n"+
			"0..n-1 for a list. It errors on a scalar. A wildcard path emits the keys of\n"+
			"every match.",
		"  yaymlq keys .services compose.yml\n"+
			"  yaymlq keys -o json .metadata.labels k8s.yaml",
		inspectKeys,
	))
	cmd.AddCommand(newInspectCommand(
		"len <path> [file...]",
		"Print the number of entries, elements, or characters at a path",
		"len prints the entry count of a mapping, the element count of a list, the\n"+
			"rune count of a string, or 0 for null. It errors on a number or boolean.",
		"  yaymlq len .services.web.ports compose.yml\n"+
			"  cat cfg.yaml | yaymlq len .",
		inspectLen,
	))
	cmd.AddCommand(newInspectCommand(
		"type <path> [file...]",
		"Print the type at a path: null, boolean, number, string, array, or object",
		"type names the value using JSON's vocabulary (object/array/string/...).",
		"  yaymlq type .spec compose.yml\n"+
			"  yaymlq type -o json .spec.replicas k8s.yaml",
		inspectType,
	))
	cmd.AddCommand(newSchemaCommand())
	tidyFlagHelp(cmd)
	return cmd
}

// queryResults resolves expr against doc, yielding either the matched
// values or — under --paths — each match's resolved path, rendered as an
// expression that parses back to the same place. Wildcards are what make
// this worth having: the values alone say that four things matched, never
// which four, so there was no route from a wildcard query to an apply
// script.
func queryResults(doc any, expr string, paths bool) ([]any, error) {
	if !paths {
		return query.Run(doc, expr)
	}
	matches, err := query.RunMatches(doc, expr)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(matches))
	for _, m := range matches {
		out = append(out, pathexpr.Format(m.Path))
	}
	return out, nil
}

func run(c *cobra.Command, opts *options, args []string) error {
	return runRead(c, &opts.readOpts, args, func(v any) ([]any, error) { return []any{v}, nil })
}

// runRead is the pipeline every read verb (get, keys, len, type) shares:
// open input, validate flags, decide the miss policy, decode the stream, then
// resolve expr in each target document and hand each match to transform,
// which says what to print. get's transform is identity; keys/len/type's is
// one-to-many (newInspectCommand). get's --paths cases below are no-ops for
// the others, whose opts.paths is always false.
func runRead(c *cobra.Command, opts *readOpts, args []string, transform func(any) ([]any, error)) error {
	if len(args) > 2 || opts.withFilename || opts.noFilename {
		return runReadFiles(c, opts, args, transform)
	}
	input, closeInput, err := openReadSource(c, args)
	if err != nil {
		return err
	}
	defer closeInput()

	if err := validateReadFlags(c, opts); err != nil {
		return err
	}
	if opts.paths && c.Flags().Changed("default") {
		return usageErr(fmt.Errorf("--default cannot be combined with --paths: a value that isn't in the document has no path"))
	}

	policy, err := resolveMissPolicy(c, *opts)
	if err != nil {
		return err
	}
	r := &readRun{
		c:         c,
		opts:      opts,
		expr:      args[0],
		transform: transform,
		policy:    policy,
		misses:    readMisses(policy, *opts),
	}
	in, err := readDocs(input, c.ErrOrStderr(), "", *opts)
	if err != nil {
		return err
	}
	r.decodedDocs = in

	notePathsAllDocs(c, opts)

	if !opts.quiet {
		r.rw = &resultWriter{out: c.OutOrStdout(), format: opts.output, print0: opts.print0}
	}
	for _, i := range r.targets {
		if err := r.doc(i); err != nil {
			return err
		}
	}
	return r.finish()
}

// runReadFiles is runRead over several inputs (#472), or over one when -H or
// --no-filename asks how it is labelled. Each file is read and queried in
// turn, in argument order, and its results carry its name unless
// --no-filename. A file that fails to open, read or parse is reported on
// stderr under its name and the rest still run; the exit code is then that
// first failure's. Otherwise a file without the path is skipped, the way
// --all-docs skips a document, and the run fails only if no file matched.
// Under -q the first match ends the run with 0, as with grep -q.
func runReadFiles(c *cobra.Command, opts *readOpts, args []string, transform func(any) ([]any, error)) error {
	if err := validateReadFlags(c, opts); err != nil {
		return err
	}
	if opts.paths && c.Flags().Changed("default") {
		return usageErr(fmt.Errorf("--default cannot be combined with --paths: a value that isn't in the document has no path"))
	}
	sources := args[1:]
	if len(sources) == 0 {
		sources = []string{"-"}
	}
	stdin := 0
	for _, s := range sources {
		if s == "-" {
			stdin++
		}
	}
	if stdin > 1 {
		return usageErr(errors.New("stdin (-) can be read only once"))
	}
	named := opts.withFilename || (len(sources) > 1 && !opts.noFilename)

	policy, err := resolveMissPolicy(c, *opts)
	if err != nil {
		return err
	}
	r := &readRun{
		c:         c,
		opts:      opts,
		expr:      args[0],
		transform: transform,
		policy:    policy,
		misses:    docMisses{lenient: true, notResolved: query.ErrNotFound},
	}
	if !opts.quiet {
		r.rw = &resultWriter{out: c.OutOrStdout(), format: opts.output, print0: opts.print0}
	}
	notePathsAllDocs(c, opts)

	failed := 0
	for _, name := range sources {
		label := name
		if name == "-" {
			label = "stdin"
		}
		if r.rw != nil {
			r.rw.file = ""
			if named {
				r.rw.file = label
			}
		}
		err := r.file(name, label+": ")
		if err == nil {
			if opts.quiet && r.misses.matched {
				return nil
			}
			continue
		}
		if failed == 0 {
			failed = codeFor(err)
		}
		stderr := c.ErrOrStderr()
		if opts.output == "json" {
			writeFileJSONError(stderr, label, err, opts.maxSugg)
		} else {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", label, annotateNotFound(err, opts.maxSugg))
		}
	}
	if failed != 0 {
		if r.rw != nil {
			if err := r.rw.flush(); err != nil {
				return ioErr(err)
			}
		}
		return silentExit{code: failed}
	}
	return r.finish()
}

// file reads one of runReadFiles' inputs and queries each of its target
// documents. prefix goes before its notes on stderr.
func (r *readRun) file(name, prefix string) error {
	input, closeInput, err := openReadSource(r.c, []string{r.expr, name})
	if err != nil {
		return err
	}
	defer closeInput()
	in, err := readDocs(input, r.c.ErrOrStderr(), prefix, *r.opts)
	if err != nil {
		return err
	}
	r.decodedDocs = in
	r.warn = tagWarnings{}
	for _, i := range r.targets {
		if err := r.doc(i); err != nil {
			return err
		}
	}
	if !r.opts.quiet {
		if n := r.warn.note(); n != "" {
			_, _ = io.WriteString(r.c.ErrOrStderr(), prefix+n)
		}
	}
	r.warn = tagWarnings{}
	return nil
}

// notePathsAllDocs warns that text-mode --paths --all-docs is ambiguous. A
// path is per-document, and text mode has nowhere to say which one, so a
// multi-document listing is ambiguous — identical paths from different
// documents, and a script built from them edits the first one repeatedly
// (#159). stderr, so stdout stays pipeable and the exit code is unchanged,
// the same shape as warnIfSymlink.
func notePathsAllDocs(c *cobra.Command, opts *readOpts) {
	if opts.paths && opts.allDocs && opts.output != "json" && !opts.quiet {
		_, _ = fmt.Fprintln(c.ErrOrStderr(),
			`note: --paths with --all-docs cannot say which document each path is in; use -o json for {"doc","path"} objects`)
	}
}

// readRun is one runRead call's state once its flags are checked and its
// input decoded: what to query and how, the decoded stream, and what has
// been found so far. rw is nil under -q, which prints nothing.
type readRun struct {
	decodedDocs
	c         *cobra.Command
	opts      *readOpts
	expr      string
	transform func(any) ([]any, error)
	policy    missPolicy
	misses    docMisses
	rw        *resultWriter
	warn      tagWarnings
}

// doc queries target document i, works out what to print for it, and prints
// it.
func (r *readRun) doc(i int) error {
	results, err := r.resolve(i)
	if err != nil {
		return err
	}
	vals, err := r.answer(results)
	if err != nil {
		return err
	}
	if r.rw == nil {
		return nil
	}
	if r.opts.paths && r.opts.output == "json" {
		if err := emitPathsJSON(r.c.OutOrStdout(), r.rw.file, i, results); err != nil {
			return ioErr(err)
		}
		return nil
	}
	for _, v := range vals {
		if err := r.rw.emit(v); err != nil {
			return err
		}
	}
	return nil
}

// resolve runs the query against document i. A miss the policy lets slide
// is no results and no error.
func (r *readRun) resolve(i int) ([]any, error) {
	results, err := queryResults(r.docs[i], r.expr, r.opts.paths)
	if err != nil {
		if err := r.misses.miss(err); err != nil {
			return nil, pathErr(err)
		}
		// Skipped, and reported by finish if no document matched at all.
		// answer has nothing to transform, so --default is what fills the
		// gap, exactly as it does on get.
		return nil, nil
	}
	if !r.opts.quiet {
		// Best-effort: matches is the same query run again, just kept in
		// matched-path form, which queryResults only produces under
		// --paths. It cannot fail here since queryResults just succeeded
		// on the same doc and expr.
		if matches, err := query.RunMatches(r.docs[i], r.expr); err == nil {
			for _, m := range matches {
				r.warn.collect(r.roots[i], m.Path)
			}
		}
	}
	return results, nil
}

// answer turns one document's results into the values to print, and counts
// the document as a match or not.
func (r *readRun) answer(results []any) ([]any, error) {
	// Transformed even under -q, which suppresses output and not the
	// question: a path that resolved and then turned out to be the wrong
	// kind of thing is a failure this verb can't answer its way out of,
	// not a missing path, so it is reported rather than counted as a
	// miss.
	var vals []any
	for _, res := range results {
		got, err := r.transform(res)
		if err != nil {
			return nil, err
		}
		vals = append(vals, got...)
	}
	switch {
	case len(results) > 0:
		// The path, not the transform's output: keys of an empty mapping
		// emits nothing, and that is a path that resolved.
		r.misses.hit()
	case r.policy.hasDefault:
		// The default stands in for the answer, not for the value this
		// verb would have been handed — `len --default 0` answers 0 for
		// a path that isn't there rather than measuring the 0 — and it
		// counts as a match for the same reason it does on get (#208).
		vals = []any{r.policy.value}
		r.misses.hit()
	}
	return vals, nil
}

// finish flushes the output and decides the exit once every target
// document has been read.
func (r *readRun) finish() error {
	if r.rw != nil {
		if err := r.rw.flush(); err != nil {
			return err
		}
	}
	r.warn.emit(r.c.ErrOrStderr())

	if (r.opts.exitStatus || r.opts.quiet) && !r.misses.matched {
		return silentExit{code: 1}
	}
	// Both of these are suppressed under -e/-q/--default (all of them soft),
	// which already report a miss their own way (#173).
	if !r.policy.soft {
		// Nothing in the stream had the path. Still a failure — --all-docs
		// is lenient about which documents match, not about matching
		// nothing.
		if err := r.misses.unresolved(); err != nil {
			return pathErr(err)
		}
		if !r.misses.matched {
			noteWildcardNoMatch(r.c, r.expr)
		}
	}
	return nil
}
