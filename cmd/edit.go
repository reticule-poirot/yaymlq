package cmd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
	"github.com/reticule-poirot/yaymlq/internal/ymledit"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// editOpts holds the flags shared by every document-editing subcommand (set,
// delete). It is embedded in each command's option struct.
type editOpts struct {
	inPlace    bool
	diff       bool
	showDiff   bool
	diffFormat string
	docIdx     int
	maxBytes   int64
	indent     int
	maxSugg    int
	allDocs    bool
	// check writes nothing and reports which files the edit would change.
	check bool
	// Only set and apply register --must-exist: delete, rename and append
	// already fail on a key the document doesn't have, so offering it there
	// would be a flag that promises something the command already does.
	mustExist bool
}

// editSource is the document an editing verb works on: the reader it comes
// from, the closer applyEdit calls before any write (Windows refuses to
// rename over an open file), and the filename — empty when the document
// arrived on stdin, which is the case --in-place has nothing to rewrite.
type editSource struct {
	reader   io.Reader
	close    func() error
	filename string
}

// editFileArg resolves the optional trailing file argument. fileArg is its
// position: 0 for apply, 1 for delete, 2 for set, append and rename, which
// take their path and value or new key first. "-" means stdin, as does
// leaving it out.
//
// It also enforces the rule every editing verb shares: --in-place needs a
// file to rewrite, so stdin input is refused, before a verb parses its own
// arguments (#211).
func editFileArg(args []string, fileArg int, inPlace bool) (string, error) {
	filename := ""
	if len(args) > fileArg && args[fileArg] != "-" {
		filename = args[fileArg]
	}
	if inPlace && filename == "" {
		return "", usageErr(errors.New("--in-place needs a file argument"))
	}
	return filename, nil
}

// editFileArgs is editFileArg for a verb that takes one or more files from
// position fileArg on. One file, or none, is editFileArg's: "" means stdin.
// Several (#472) have to be written somewhere, so they need --in-place or
// --diff; their edited documents can't share stdout. Each has to be a
// distinct file, since two edits of one file would each start from the
// original and the second write would undo the first.
func editFileArgs(args []string, fileArg int, opts editOpts) ([]string, error) {
	if len(args) <= fileArg+1 {
		name, err := editFileArg(args, fileArg, opts.inPlace)
		return []string{name}, err
	}
	files := args[fileArg:]
	if !opts.inPlace && !opts.diff && !opts.check {
		return nil, usageErr(errors.New("editing several files needs --in-place/-i, --diff or --check; their edited documents can't share stdout"))
	}
	if slices.Contains(files, "-") {
		return nil, usageErr(errors.New("stdin (-) can't be one of several files to edit"))
	}
	return files, distinctFiles(files)
}

// distinctFiles refuses two names for one file: the same name twice, or a
// link and its target. A name that can't be stat'ed is left for the open to
// report.
func distinctFiles(files []string) error {
	seen := make([]os.FileInfo, 0, len(files))
	names := make([]string, 0, len(files))
	for _, name := range files {
		info, err := os.Stat(name)
		if err != nil {
			continue
		}
		for i, prev := range seen {
			if os.SameFile(prev, info) {
				return usageErr(fmt.Errorf("%s and %s are the same file; name it once", names[i], name))
			}
		}
		seen = append(seen, info)
		names = append(names, name)
	}
	return nil
}

// editFiles runs mutate over files, as editFileArgs resolved them. One file is
// applyEdit's. Several are each read, edited and verified in memory first,
// and written only if every one of them succeeded: a file that fails is
// reported on stderr under its name, nothing is written, and the exit code is
// the first failure's. A write that fails after that names the files already
// written, since those can't be taken back.
func editFiles(c *cobra.Command, files []string, opts editOpts, mutate func(docs []*yaml.Node, targets []int) error) error {
	if len(files) == 1 {
		src, err := openEditSource(c, files[0])
		if err != nil {
			return err
		}
		return applyEdit(c, src, opts, mutate)
	}
	if err := validateEditFlags(c, opts); err != nil {
		return err
	}
	type edited struct {
		name      string
		data, out []byte
	}
	done := make([]edited, 0, len(files))
	failed := 0
	for _, name := range files {
		src, err := openEditSource(c, name)
		var data, out []byte
		if err == nil {
			data, out, err = readAndEdit(c, src, opts, name+": ", mutate)
		}
		if err != nil {
			_, _ = fmt.Fprintf(c.ErrOrStderr(), "%s: %v\n", name, err)
			if failed == 0 {
				failed = codeFor(err)
			}
			continue
		}
		done = append(done, edited{name: name, data: data, out: out})
	}
	if failed != 0 {
		if opts.inPlace {
			_, _ = fmt.Fprintln(c.ErrOrStderr(), "no file was written")
		}
		return silentExit{code: failed}
	}
	changed := false
	for i, e := range done {
		err := writeEdited(c, editSource{filename: e.name}, opts, e.data, e.out)
		if errors.Is(err, errWouldChange) {
			changed = true
			continue
		}
		if err != nil {
			if i == 0 {
				return fmt.Errorf("%s: %w", e.name, err)
			}
			written := make([]string, i)
			for j := range i {
				written[j] = done[j].name
			}
			return fmt.Errorf("%s: %w (already written: %s)", e.name, err, strings.Join(written, ", "))
		}
	}
	if changed {
		return errWouldChange
	}
	return nil
}

// openEditSource opens filename, or takes the document from stdin when it is
// empty. Called once a verb has parsed its own arguments, so a bad path or an
// unparseable value never leaves an open file behind.
//
// The gosec exemption is the cost of sharing this: filename is the file
// argument the user typed, and opening the file you were asked to edit is
// what the command is for, but gosec can't trace that through a parameter.
func openEditSource(c *cobra.Command, filename string) (editSource, error) {
	src := editSource{reader: c.InOrStdin(), filename: filename}
	if filename == "" {
		if err := refuseInteractiveStdin(c); err != nil {
			return editSource{}, err
		}
		return src, nil
	}
	file, err := os.Open(filename) //nolint:gosec // G304: filename is the user's own file argument, see above
	if err != nil {
		return editSource{}, ioErr(err)
	}
	src.reader, src.close = file, file.Close
	return src, nil
}

// applyEdit is the read → mutate → write pipeline behind the editing
// subcommands. It reads YAML from src (closing it before any write, which
// Windows requires before os.Rename), runs mutate against the doc at
// opts.docIdx, then either rewrites src.filename (opts.inPlace) or writes the
// whole stream to the command's stdout.
func applyEdit(c *cobra.Command, src editSource, opts editOpts, mutate func(docs []*yaml.Node, targets []int) error) error {
	if err := validateEditFlags(c, opts); err != nil {
		if src.close != nil {
			_ = src.close()
		}
		return err
	}

	data, out, err := readAndEdit(c, src, opts, "", mutate)
	if err != nil {
		return err
	}
	return writeEdited(c, src, opts, data, out)
}

// readAndEdit reads src, closing it, and returns its text and the edited
// text: everything applyEdit does but the write. prefix goes before its
// notes on stderr.
func readAndEdit(c *cobra.Command, src editSource, opts editOpts, prefix string, mutate func(docs []*yaml.Node, targets []int) error) (data, out []byte, err error) {
	data, err = readCapped(src.reader, opts.maxBytes)
	if src.close != nil {
		_ = src.close()
	}
	if err != nil {
		return nil, nil, err
	}

	// Split once, here, and shared by every fixup that reads the raw text: a
	// fixup splitting the input its own way can disagree with the parser
	// about where a line ends (#254). Computed per stream rather than per
	// document, which would redo this full-input scan for every document —
	// O(documents × input size) instead of O(input size) (#71).
	data = toUTF8(data)
	lines := sourceLines(data)

	// The width of the text an edit inserts and of what it re-renders.
	indent := opts.indent
	if !c.Flags().Changed("indent") {
		if n := detectIndent(lines); n > 0 {
			indent = n
		}
	}
	out, err = trySplice(c, data, lines, opts, indent, prefix, mutate)
	return data, out, err
}

// validateEditFlags checks every editOpts combination that doesn't need
// the document itself — before any read, matching the read side's
// validateReadFlags, which runs before readDocs. All run before any write,
// so a rejected invocation leaves the target untouched — #118 was a check
// of this family that didn't fire, and it turned `set -i --diff-format
// json` into a silent write; #323 was all four paying for a read (and the
// decode after it) they were always going to refuse.
func validateEditFlags(c *cobra.Command, opts editOpts) error {
	if opts.check && opts.inPlace {
		return usageErr(errors.New("--check and --in-place are contradictory: --check never writes"))
	}
	if opts.showDiff && !opts.inPlace {
		return usageErr(fmt.Errorf("--show-diff requires --in-place/-i; without it the edited document already goes to stdout"))
	}
	if opts.showDiff && opts.diff {
		return usageErr(fmt.Errorf("--diff and --show-diff are contradictory: --diff previews without writing, --show-diff writes and then prints the diff"))
	}
	// Checked before the format value itself: --diff-format only affects the
	// two branches that render a diff, so accepting it without either would
	// silently fall through to the in-place write.
	if c.Flags().Changed("diff-format") && !opts.diff && !opts.showDiff {
		return usageErr(fmt.Errorf("--diff-format requires --diff, --dry-run, or --show-diff"))
	}
	if !validDiffFormat(opts.diffFormat) {
		return usageErr(fmt.Errorf("unknown --diff-format %q (want text|json)", opts.diffFormat))
	}
	if err := validateMaxSuggestions(opts.maxSugg); err != nil {
		return err
	}
	if c.Flags().Changed("indent") && opts.indent < 1 {
		return usageErr(fmt.Errorf("--indent must be at least 1, got %d", opts.indent))
	}
	return nil
}

// trySplice runs the edit on its own decode of data and splices the result
// into the source (splice.go), re-rendering what it cannot splice
// (rerender.go). A UTF-8 byte order mark is set aside for the splice, whose
// offsets count from after it, and put back on the result. lines is data's
// sourceLines split from applyEdit; it is reused as is when there is no BOM
// (bytes.CutPrefix then returns data itself) and recomputed only when there
// is one.
func trySplice(c *cobra.Command, data []byte, lines []string, opts editOpts, indent int, prefix string, mutate func(docs []*yaml.Node, targets []int) error) ([]byte, error) {
	docs, err := decodeNodes(data)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, fmt.Errorf("no YAML documents on input")
	}
	noteNewerYAML(c.ErrOrStderr(), prefix, data)
	if err := validateDocSelection(c, opts.docIdx, opts.allDocs); err != nil {
		return nil, err
	}
	targets, err := docTargets(opts.docIdx, opts.allDocs, len(docs))
	if err != nil {
		return nil, err
	}
	snap := snapshotTree(docs)
	if err := mutate(docs, targets); err != nil {
		if errors.Is(err, ymledit.ErrUnsupported) {
			return nil, usageErr(err)
		}
		return nil, annotateNotFound(err, opts.maxSugg)
	}
	body, bom := bytes.CutPrefix(data, []byte(utf8BOM))
	if bom {
		lines = sourceLines(body)
	}
	out, err := spliceEdit(body, lines, docs, snap, indent)
	if err != nil || !bom {
		return out, err
	}
	return append([]byte(utf8BOM), out...), nil
}

// writeEdited delivers an edited stream: as a diff, over the file, or to
// stdout.
func writeEdited(c *cobra.Command, src editSource, opts editOpts, data, out []byte) error {
	if opts.check {
		return checkEdited(c, src.filename, opts, data, out)
	}
	if opts.diff {
		return ioErr(emitDiff(c, src.filename, data, out, opts.diffFormat))
	}

	if opts.inPlace {
		warnIfSymlink(c, src.filename)
		if err := writeFileAtomic(src.filename, out); err != nil {
			return ioErr(err)
		}
		// Written first, then reported: the diff is an account of a change
		// that already happened, so it must never be printed for a write
		// that failed.
		if opts.showDiff {
			return ioErr(emitDiff(c, src.filename, data, out, opts.diffFormat))
		}
		return nil
	}

	_, err := c.OutOrStdout().Write(out)
	return ioErr(err)
}

// checkEdited is --check: nothing is written, and a file the edit would
// change is named on stdout, or shown as a diff under --diff, and makes the
// run exit 5 (errWouldChange). A file already in shape prints nothing.
func checkEdited(c *cobra.Command, filename string, opts editOpts, data, out []byte) error {
	if bytes.Equal(data, out) {
		return nil
	}
	if opts.diff {
		if err := emitDiff(c, filename, data, out, opts.diffFormat); err != nil {
			return ioErr(err)
		}
		return errWouldChange
	}
	name := filename
	if name == "" {
		name = "stdin"
	}
	if _, err := fmt.Fprintln(c.OutOrStdout(), name); err != nil {
		return ioErr(err)
	}
	return errWouldChange
}

// editTargets runs edit against each target document under docMisses' rule
// (#170, #175): a document the path doesn't resolve in is skipped, and the
// run fails only if no document matched, so a flag means the same on reads
// and edits. A miss is ymledit.ErrNotResolved: a missing key, a scalar in the
// way, an index out of range, an empty document.
//
// With one target this is just edit(target) and its error.
func editTargets(targets []int, edit func(i int) error) error {
	misses := docMisses{lenient: true, notResolved: ymledit.ErrNotResolved}
	for _, i := range targets {
		err := edit(i)
		if err == nil {
			misses.hit()
			continue
		}
		if err := misses.miss(err); err != nil {
			return err
		}
	}
	return misses.unresolved()
}

// runPathEdit is delete's and rename's shared flow: parse <path>, open the
// source, and run edit against each target document's node, under
// editTargets' leniency. fileArg is the trailing file argument's position
// (see editFileArg) — 1 for delete, 2 for rename, since rename also takes
// the new key before it.
func runPathEdit(c *cobra.Command, opts *editOpts, args []string, fileArg int, edit func(doc *yaml.Node, segs []pathexpr.Segment) error) error {
	files, err := editFileArgs(args, fileArg, *opts)
	if err != nil {
		return err
	}
	segs, err := pathexpr.Parse(args[0])
	if err != nil {
		return pathErr(err)
	}

	return editFiles(c, files, *opts, func(docs []*yaml.Node, targets []int) error {
		return editTargets(targets, func(i int) error {
			return edit(docs[i], segs)
		})
	})
}

// indentUsage is --indent's help, the same on every editing verb. The splice
// never re-indents what the source holds, so the width applies only to the
// lines an edit inserts.
const indentUsage = "spaces per indent level of the lines an edit inserts; existing lines keep their own. Auto-detected from the source when not given"

// allDocsSkips and allDocsCreates are the two things --all-docs can mean to
// an editing verb. It selects documents rather than asserting every one has
// the path (#170/#175), so a document the path doesn't resolve in is skipped
// — except on a verb that creates what it can't find, where nothing is ever
// skipped and the key lands in every document, --must-exist being the opt-out
// (#164). #202 was all five verbs sharing the first wording. allDocsPerOp is
// apply's, whose script mixes the two (#360).
const (
	allDocsSkips   = "edit every document in the stream, skipping those the path isn't in"
	allDocsCreates = "edit every document in the stream; a document without the path has it created, not skipped — --must-exist skips instead"
	allDocsPerOp   = "edit every document in the stream; set ops create the path where it's missing (--must-exist skips instead), other ops skip those documents"
)

// bindEditFlags registers the flags every editing verb shares: set and append
// (via bindValueEditFlags), delete, rename and apply. One registration point
// keeps them offering the same set.
//
// allDocsUsage differs per caller: set passes allDocsCreates, apply
// allDocsPerOp, the other three allDocsSkips. The creating verbs are the ones
// offering --must-exist; TestAllDocsUsageSaysWhetherTheVerbCreates keeps the
// two in agreement.
//
// --diff and --dry-run both set opts.diff. --max-suggestions matches the read
// verbs', since an edit reports a missed key the way a read does.
func bindEditFlags(cmd *cobra.Command, opts *editOpts, allDocsUsage string) {
	f := cmd.Flags()
	f.BoolVarP(&opts.inPlace, "in-place", "i", false, "rewrite the file instead of printing to stdout")
	f.IntVar(&opts.docIdx, "doc", 0, "index of the document to edit in a multi-doc stream")
	f.Int64Var(&opts.maxBytes, "max-bytes", opts.maxBytes, "max input bytes to buffer; 0 = unlimited (bounds input size, not peak memory)")
	f.IntVar(&opts.indent, "indent", 2, indentUsage)
	f.IntVar(&opts.maxSugg, "max-suggestions", defaultMaxSuggestions, "max keys a \"no such key\" error lists; 0 = all of them")
	const usage = "print a unified diff of the change instead of writing or printing the document"
	f.BoolVar(&opts.diff, "diff", false, usage)
	f.BoolVar(&opts.diff, "dry-run", false, usage+" (alias for --diff)")
	f.BoolVar(&opts.allDocs, "all-docs", false, allDocsUsage)
	f.BoolVar(&opts.showDiff, "show-diff", false, "with --in-place/-i: write the file and print a unified diff of what changed")
	f.StringVar(&opts.diffFormat, "diff-format", "text", "--diff/--dry-run/--show-diff output format: text|json")
	f.BoolVar(&opts.check, "check", false, "write nothing; list each file the edit would change and exit 5 if any would (with --diff, print their diffs instead)")
}

// emitDiff renders the change between old and updated in the requested
// format. Shared by --diff (which renders instead of writing) and
// --show-diff (which renders after writing), so the two can't drift apart.
func emitDiff(c *cobra.Command, filename string, old, updated []byte, format string) error {
	name := filename
	if name == "" {
		name = "stdin"
	}
	if format == "json" {
		return writeDiffJSON(c.OutOrStdout(), name, old, updated)
	}
	_, err := io.WriteString(c.OutOrStdout(), unifiedDiff(name, old, updated))
	return err
}

// writeFileAtomic replaces name's contents in a way that never leaves a
// truncated file behind: it writes a sibling temp file, flushes it to disk,
// then renames it over name (atomic on the same filesystem). If name is a
// symlink it is replaced, not written through. The target's POSIX permission
// bits are preserved — ownership, ACLs, and extended attributes are not,
// since the file is replaced rather than modified in place.
func writeFileAtomic(name string, data []byte) error {
	dir := filepath.Dir(name)

	// Every caller has just successfully opened name for reading, so a Stat
	// failure here means the ground shifted underneath us (removed or
	// replaced concurrently) — that's worth failing on, not papering over
	// with an invented permission that ignores the process umask.
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	perm := info.Mode().Perm()

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(name)+".yaymlq-*")
	if err != nil {
		// Reported against name, not the generated temp file: os.CreateTemp's
		// own error (a *fs.PathError) names the random temp filename it tried
		// to create (e.g. ".c.yaml.yaymlq-3070855576"), which is confusing to
		// see for someone who doesn't know --in-place writes a sibling file
		// first. The underlying cause (e.g. "permission denied") is kept via
		// %w; only the path component of the PathError is dropped.
		cause := err
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			cause = pathErr.Err
		}
		return fmt.Errorf("cannot create a temp file to write %s atomically: %w", name, cause)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op once the rename succeeds

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	// Chmod the open descriptor, not the path: os.Chmod follows symlinks, so
	// chmod-by-name would let a symlink swapped in at tmpName (visible to a
	// directory watcher the instant CreateTemp creates it) redirect the
	// permission change onto an attacker-chosen target instead of this temp
	// file. A descriptor-based chmod can't be redirected by a name change.
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, name); err != nil {
		return err
	}

	// Best-effort: sync dir so the completed rename survives power loss; the
	// content was fsync'd before it. Errors are ignored: this only strengthens a
	// guarantee already met, is a no-op where syncing a directory means nothing
	// (Windows), and must not fail a finished edit. dir is filepath.Dir of a path
	// the caller already opened; gosec's G304 can't trace that through
	// filepath.Dir.
	if f, err := os.Open(dir); err == nil { //nolint:gosec // G304: dir derives from a path the caller already opened
		_ = f.Sync()
		_ = f.Close()
	}
	return nil
}

// warnIfSymlink prints a one-line stderr note when name is a symlink, since
// writeFileAtomic replaces the link itself rather than writing through it —
// an edit to a symlinked path silently never reaches whatever it points at.
// Best-effort: an Lstat failure here isn't reported, since writeFileAtomic
// will surface the real error shortly after.
func warnIfSymlink(c *cobra.Command, name string) {
	info, err := os.Lstat(name)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return
	}
	target, err := os.Readlink(name)
	if err != nil {
		target = "its target"
	}
	_, _ = fmt.Fprintf(c.ErrOrStderr(), "note: %s is a symlink; replacing the link, not %s\n", name, target)
}

// detectIndent returns the source document's indent width in spaces — the
// smallest nonzero amount of leading whitespace on any line — or 0 if there's
// nothing to measure (a flat document, or one with no indented lines at all).
// Used as the default for --indent so re-serializing a 4-space file doesn't
// silently reflow it to the flag's default of 2.
func detectIndent(lines []string) int {
	best := 0
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		n := len(line) - len(trimmed)
		if n == 0 || len(trimmed) == 0 {
			continue // unindented, or blank/whitespace-only
		}
		if best == 0 || n < best {
			best = n
		}
	}
	return best
}

func decodeNodes(data []byte) ([]*yaml.Node, error) {
	dec := newDecoder(data)
	var docs []*yaml.Node
	var lines []string
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, explainParseError(data, err)
		}
		// The map-decode path rejects a collection used as a mapping key;
		// without this the node path would accept a template directive and
		// rewrite it into explicit-key form on the way out.
		if err := rejectMappingKeys(&n, data); err != nil {
			return nil, err
		}
		if err := rejectSwallowedMarker(&n, data, &lines); err != nil {
			return nil, err
		}
		if err := rejectNonConforming(&n, data, &lines); err != nil {
			return nil, err
		}
		// A node decode checks no keys at all, so on its own an edit would
		// accept a document every read refuses as a duplicate. Decoding the
		// tree once runs the same checks a read does, then rejectEqualKeys
		// the duplicate-key ones.
		// On a copy, because the tree is what the edit writes back.
		read := cloneNode(&n, map[*yaml.Node]*yaml.Node{})
		retagForRead(read)
		var probe any
		if err := decodeNode(read, &probe); err != nil {
			return nil, explainParseError(data, err)
		}
		if err := rejectEqualKeys(&n); err != nil {
			return nil, err
		}
		docs = append(docs, &n)
	}
	return docs, nil
}

const utf8BOM = "\xef\xbb\xbf"

// toUTF8 transcodes a UTF-16 stream, which yaml.v4 reads by its byte order
// mark, to UTF-8 without one: the splice counts offsets in the decoded text,
// and the result has always been written as UTF-8. Anything else is returned
// as it is.
func toUTF8(data []byte) []byte {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(data, []byte("\xff\xfe")):
		order = binary.LittleEndian
	case bytes.HasPrefix(data, []byte("\xfe\xff")):
		order = binary.BigEndian
	default:
		return data
	}
	data = data[2:]
	u := make([]uint16, len(data)/2)
	for i := range u {
		u[i] = order.Uint16(data[2*i:])
	}
	return []byte(string(utf16.Decode(u)))
}
