package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// defaultMaxBytes caps how much input yaymlq will buffer. It guards against
// memory exhaustion from an oversized or hostile file/stream. A value of 0 on
// the --max-bytes flag disables the cap.
const defaultMaxBytes int64 = 64 << 20 // 64 MiB

// errInputTooLarge is returned when the input exceeds the configured cap.
var errInputTooLarge = errors.New("input too large")

// readOpts is the part of a read verb's flags the shared prologue owns: what
// get and keys/len/type both ask for, in the same words. Embedded in options
// and inspectOptions, so each verb still binds its flags to one struct and
// opts.output still reads as its own field.
//
// paths is the one member only get registers — --paths is a route from a
// query to an edit, which keys/len/type have nothing to offer. It stays false
// for them.
type readOpts struct {
	output   string
	print0   bool
	paths    bool
	docIdx   int
	allDocs  bool
	maxBytes int64
	maxSugg  int

	// The three flags that say a path missing is expected rather than an
	// error, shared by all four read verbs since #213. resolveMissPolicy
	// settles what they mean together.
	quiet      bool
	exitStatus bool
	defValue   string

	// asString turns off the YAML parse of defValue, the same question -s
	// answers about set/append's <value>. A placeholder is the usual thing to
	// hand --default, and the likeliest one, `-`, is a YAML sequence (#232).
	asString bool

	// Whether each result is prefixed with its file's name, which by default
	// it is when there are two or more files (#472), as with grep.
	withFilename bool
	noFilename   bool
}

// bindReadFlags registers the flags every read verb (get, keys, len, type)
// shares, the read side's bindEditFlags. --doc and --all-docs have one usage
// text here, since no read verb creates anything.
//
// defaultUsage differs: get's --default prints the value as given, while
// keys/len/type's skips the transform, since inspecting a default would mean
// nothing for len/type and repeat keys's work for keys.
//
// --paths is get's alone and get registers it.
func bindReadFlags(cmd *cobra.Command, opts *readOpts, defaultUsage string) {
	f := cmd.Flags()
	f.StringVarP(&opts.output, "output", "o", opts.output, "output format: yaml|json|raw")
	f.BoolVarP(&opts.print0, "print0", "0", false, "NUL-separate multiple results instead of newline, for xargs -0; implies -o raw")
	f.IntVar(&opts.docIdx, "doc", 0, "index of the document to query in a multi-doc stream")
	f.BoolVar(&opts.allDocs, "all-docs", false, "query every document in the stream")
	f.Int64Var(&opts.maxBytes, "max-bytes", opts.maxBytes, "max input bytes to buffer; 0 = unlimited (bounds input size, not peak memory)")
	f.IntVar(&opts.maxSugg, "max-suggestions", opts.maxSugg, "max keys a \"path not found\" error lists; 0 = all of them")
	f.StringVar(&opts.defValue, "default", "", defaultUsage)
	f.BoolVarP(&opts.exitStatus, "exit-status", "e", false, "exit 1 (no output) when the path has no match")
	f.BoolVarP(&opts.quiet, "quiet", "q", false, "no output; exit 0 on a match, 1 otherwise (mirrors grep -q)")
	f.BoolVarP(&opts.asString, "string", "s", false, "treat --default as a string, not parsed YAML")
	f.BoolVarP(&opts.withFilename, "with-filename", "H", false, "prefix each result with its file name, even for one file")
	f.BoolVar(&opts.noFilename, "no-filename", false, "never prefix results with a file name, even for several files")
}

// readCapped reads all of r into memory, refusing to buffer more than limit
// bytes. limit == 0 means unlimited; a negative limit is a usage error — it
// can only come from a misconfigured --max-bytes (e.g. a wrapper script's
// arithmetic going negative), and silently treating it as "unlimited" would
// turn that mistake into exactly the exposure the flag exists to prevent.
func readCapped(r io.Reader, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, usageErr(fmt.Errorf("--max-bytes must be >= 0 (0 = unlimited), got %d", limit))
	}
	if limit == 0 {
		data, err := io.ReadAll(r)
		return data, ioErr(err)
	}
	// Read exactly limit bytes (never limit+1: that overflows and silently
	// disables the cap when limit == math.MaxInt64). If that fills the
	// buffer, one more byte is read directly from r to tell "input is
	// exactly limit bytes" from "input is larger and got cut off".
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, ioErr(err)
	}
	if int64(len(data)) == limit {
		var extra [1]byte
		n, err := io.ReadFull(r, extra[:])
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, ioErr(err)
		}
		if n > 0 {
			return nil, ioErr(fmt.Errorf("%w: exceeds %d bytes; raise --max-bytes (0 = unlimited) to override", errInputTooLarge, limit))
		}
	}
	return data, nil
}

// validateDocSelection checks --doc/--all-docs for a usage error before any
// input is read: --doc explicitly set together with --all-docs is a silent
// contradiction otherwise (targets ends up built from every document,
// discarding --doc entirely with no warning), and a negative --doc is
// always out of range — rejecting it up front avoids decodeDocs' early-stop
// optimization being defeated (a negative want never satisfies its
// len(docs) > want check, so the whole stream gets decoded first) for no
// benefit, since the index was never going to be valid.
func validateDocSelection(c *cobra.Command, docIdx int, allDocs bool) error {
	if allDocs && c.Flags().Changed("doc") {
		return usageErr(errors.New("--doc and --all-docs cannot be used together"))
	}
	if !allDocs && docIdx < 0 {
		return usageErr(fmt.Errorf("--doc must be >= 0, got %d", docIdx))
	}
	return nil
}

// resolveOutputFormat settles the output format from -o, --print0 and
// --paths and rejects contradictions between them. It is one function
// because the order matters: --print0 and --paths both mean raw, so their
// conflict check has to run before raw is assigned, or it compares "raw"
// with "raw" and never fires (#123).
//
// It takes the current value rather than a default, because root starts at
// "yaml" and the inspect verbs at "raw"; only Changed("output") and the value
// are read, so both callers share it.
func resolveOutputFormat(c *cobra.Command, output string, print0, paths bool) (string, error) {
	// Both flags emit plain text rather than a rendered value, so both
	// force raw and both reject an -o that contradicts it. The exception is
	// --paths with -o json, which is not a rendered value either: it is the
	// one form that can carry a path's document index alongside it (#159),
	// so it is allowed through and handled by the caller.
	pathsJSON := paths && c.Flags().Changed("output") && output == "json"
	forced := ""
	switch {
	case print0:
		forced = "--print0/-0"
	case paths && !pathsJSON:
		forced = "--paths"
	}
	if forced != "" {
		if c.Flags().Changed("output") && output != "raw" {
			return "", usageErr(fmt.Errorf("%s only makes sense with raw output, not -o %s", forced, output))
		}
		output = "raw"
	}
	if !validOutputFormat(output) {
		return "", usageErr(fmt.Errorf("unknown output format %q (want yaml|json|raw)", output))
	}
	return output, nil
}

// decodeDocs decodes the YAML document stream in data, returning each
// document's decoded value alongside the *yaml.Node it came from — the
// node a caller needs to tell what, if anything, an unknown YAML tag cost
// the decode (see tagwarn.go).
//
// When all is false, decoding stops as soon as document index `want` has been
// read, so a huge trailing stream is never parsed just to reach an early
// document.
func decodeDocs(data []byte, want int, all bool) ([]any, []*yaml.Node, error) {
	dec := newDecoder(data)
	var docs []any
	var roots []*yaml.Node
	var lines []string
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, explainParseError(data, err)
		}
		// Before decodeNode: decoding a mapping or sequence used as a
		// mapping key into `any` fails with "cannot use '[]interface {}{...}'
		// as a map key" — accurate, but Go syntax a caller never typed.
		// rejectMappingKeys gives the same refusal decodeNodes already does
		// on the edit side (#355), so both halves of the CLI describe the
		// same input the same way.
		if err := rejectMappingKeys(&n, data); err != nil {
			return nil, nil, err
		}
		if err := rejectSwallowedMarker(&n, data, &lines); err != nil {
			return nil, nil, err
		}
		if err := rejectNonConforming(&n, data, &lines); err != nil {
			return nil, nil, err
		}
		retagForRead(&n)
		// Through the node so the keys can be checked; the decode's own
		// errors still come first. yaml.v4 itself rejects alias-expansion
		// bombs with "excessive aliasing"; surface that and any other parse
		// error.
		var doc any
		if err := decodeNode(&n, &doc); err != nil {
			return nil, nil, explainParseError(data, err)
		}
		if err := rejectEqualKeys(&n); err != nil {
			return nil, nil, err
		}
		// After rejectEqualKeys, not before: that check's identity is the
		// node's own tag and decoded value, and two keys that decode to the
		// same instant (`2024-06-01` beside `2024-6-1`) must still collide
		// there the way an exact repeat does. Retagging first would make
		// them two distinct strings and silently accept what get already
		// refuses.
		if retagTimestamps(&n) {
			doc = nil
			if err := decodeNode(&n, &doc); err != nil {
				return nil, nil, explainParseError(data, err)
			}
		}
		docs = append(docs, doc)
		// n is the Decoder's DocumentNode wrapper, not the root value
		// itself — Content[0] is what a path actually walks (lookupNode,
		// tagwarn.go), and is nil for a document with nothing in it (a
		// stream holding only "---").
		var root *yaml.Node
		if len(n.Content) == 1 {
			root = n.Content[0]
		}
		roots = append(roots, root)
		if !all && want >= 0 && len(docs) > want {
			break
		}
	}
	return docs, roots, nil
}

// rejectEqualKeys refuses a mapping holding two keys that decode to the same
// value. yaml.v4 refuses a key written twice the same way, but compares only
// the text, so `7` beside `0o7`, `true` beside `True` or `null` beside `~`
// passed and decoded as one key, the later value silently replacing the
// earlier (found on #300). YAML 1.2 makes two keys with the same tag and
// canonical value duplicates, which is what is compared here: the tag and the
// decoded value, with Go's ==, so NaN matches nothing and int 1 never matches
// float 1.0. An alias key counts as the key it names. A merge key is skipped:
// a key written beside `<<` overrides the merged one by design.
//
// It also enforces yaml.v4's own rule, which decodeNode turns off: two keys
// of the same kind with the same text, as written, so `"1"` beside `1` and a
// second `<<` are refused too. yaml.v4 compares every pair of keys, which made
// one wide mapping cost O(keys²) to read (#472); both rules here are map
// lookups.
func rejectEqualKeys(n *yaml.Node) error {
	type identity struct {
		tag   string
		value any
	}
	type text struct {
		kind  yaml.Kind
		value string
	}
	if n.Kind == yaml.MappingNode {
		seen := make(map[identity]*yaml.Node, len(n.Content)/2)
		spelled := make(map[text]*yaml.Node, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			written, k := n.Content[i], n.Content[i]
			t := text{kind: written.Kind, value: written.Value}
			if prev, dup := spelled[t]; dup {
				return duplicateKeyErr(written, prev)
			}
			spelled[t] = written
			if k.Kind == yaml.AliasNode && k.Alias != nil {
				k = k.Alias
			}
			if k.Kind != yaml.ScalarNode || k.ShortTag() == "!!merge" {
				continue
			}
			id := identity{tag: k.ShortTag(), value: k.Value}
			switch {
			case isNegativeZero(k):
				id = identity{tag: "!!int", value: 0}
			case id.tag != "!!str":
				var v any
				if decodeNode(k, &v) != nil {
					continue
				}
				id.value = v
			}
			if prev, dup := seen[id]; dup {
				return duplicateKeyErr(written, prev)
			}
			seen[id] = written
		}
	}
	for _, c := range n.Content {
		if err := rejectEqualKeys(c); err != nil {
			return err
		}
	}
	return nil
}

// retagTimestamps rewrites every scalar yaml.v4 would decode to time.Time
// (tag !!timestamp) to !!str, so decoding n gives back the source's own text.
// time.Time is the only non-JSON type yaml.v4 hands back into an `any`, and
// several spellings (`2024-06-01`, `2024-06-01 00:00:00`, `2024-6-1`) decode
// to the same instant, so this has to run before the decode, not after.
//
// Keys too: a date-like key would decode to a time.Time, forcing the mapping
// into map[any]any and making keys/--paths print a spelling set can't
// resolve, so set would add a second key beside the real one (#321).
//
// Reports whether it changed anything, so a caller already holding a
// decoded value can skip redecoding a document with no timestamp in it.
func retagTimestamps(n *yaml.Node) bool {
	changed := false
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!timestamp" {
		n.Tag = "!!str"
		changed = true
	}
	for _, c := range n.Content {
		if retagTimestamps(c) {
			changed = true
		}
	}
	return changed
}

// prevText is the spelling of a key node as rejectEqualKeys reports it: an
// alias key by the key it names.
func duplicateKeyErr(written, prev *yaml.Node) error {
	return parseErr(fmt.Errorf("parsing YAML: line %d: mapping key %q already defined at line %d as %q", written.Line, prevText(written), prev.Line, prevText(prev)))
}

func prevText(k *yaml.Node) string {
	if k.Kind == yaml.AliasNode && k.Alias != nil {
		return k.Alias.Value
	}
	return k.Value
}

// openReadSource opens the optional trailing file argument, args[1], or
// takes the document from stdin when there is none or it is "-". Read verbs
// spell their arguments "<path> [file]", so unlike edits they need no
// position (editFileArg).
//
// The returned close is never nil; for stdin it does nothing.
//
// No gosec exemption is needed where openEditSource has one: G304 only fires
// on a filename passed as its own parameter, not one read out of args.
func openReadSource(c *cobra.Command, args []string) (io.Reader, func(), error) {
	if len(args) < 2 || args[1] == "-" {
		if err := refuseInteractiveStdin(c); err != nil {
			return nil, nil, err
		}
		return c.InOrStdin(), func() {}, nil
	}
	file, err := os.Open(args[1])
	if err != nil {
		return nil, nil, ioErr(err)
	}
	return file, func() { _ = file.Close() }, nil
}

// validateReadFlags makes the checks both read verbs make before reading
// anything, in the order they both made them, and settles o.output to the
// format the run will actually use.
//
// resolveOutputFormat is called here rather than left to render() so a bad -o
// value is a usage error (exit 3) even under --quiet, which never calls
// render() at all.
func validateReadFlags(c *cobra.Command, o *readOpts) error {
	if o.withFilename && o.noFilename {
		return usageErr(errors.New("-H/--with-filename and --no-filename contradict each other; pass one"))
	}
	format, err := resolveOutputFormat(c, o.output, o.print0, o.paths)
	if err != nil {
		return err
	}
	o.output = format
	if err := validateDocSelection(c, o.docIdx, o.allDocs); err != nil {
		return err
	}
	return validateMaxSuggestions(o.maxSugg)
}

// decodedDocs is a read verb's decoded input: every document as a value and
// as a node, and the indexes of the ones this run covers.
type decodedDocs struct {
	docs    []any
	roots   []*yaml.Node
	targets []int
}

// readDocs reads the whole input and decodes it into the documents a read
// verb works on.
//
// It is called after the verb's own flag checks, not before: which errors a
// mistaken invocation reports first is part of the surface, and reading
// megabytes to then reject the flags would change it.
//
// label prefixes its notes on stderr: "" for a lone input, the file's name
// and ": " when there are several.
func readDocs(input io.Reader, stderr io.Writer, label string, o readOpts) (decodedDocs, error) {
	data, err := readCapped(input, o.maxBytes)
	if err != nil {
		return decodedDocs{}, err
	}
	docs, roots, err := decodeDocs(data, o.docIdx, o.allDocs)
	if err != nil {
		return decodedDocs{}, err
	}
	if !o.quiet {
		noteNewerYAML(stderr, label, data)
	}
	if len(docs) == 0 {
		// Unclassified on purpose, so it exits 1 rather than 2: the stream
		// parsed fine, it just holds nothing to query or edit (#209).
		return decodedDocs{}, fmt.Errorf("no YAML documents on input")
	}
	targets, err := docTargets(o.docIdx, o.allDocs, len(docs))
	if err != nil {
		return decodedDocs{}, err
	}
	return decodedDocs{docs: docs, roots: roots, targets: targets}, nil
}

// docTargets lists the documents a run covers: every one of them under
// --all-docs, or the single one --doc selected. n is how many were decoded
// and is expected to be positive — an empty stream is its caller's error to
// report (#209), not a run over no documents.
//
// It is also the only bounds check on --doc, for the read and edit sides
// alike (#212). It checks i < 0 itself rather than relying on
// validateDocSelection having refused a negative --doc earlier, so the check
// stands on its own.
func docTargets(docIdx int, allDocs bool, n int) ([]int, error) {
	if allDocs {
		targets := make([]int, n)
		for i := range targets {
			targets[i] = i
		}
		return targets, nil
	}
	if docIdx < 0 || docIdx >= n {
		return nil, usageErr(fmt.Errorf("document index %d out of range (%d documents)", docIdx, n))
	}
	return []int{docIdx}, nil
}

// templateDirectiveLine returns the 1-based line of the first unquoted "{{"
// in data, or 0 if there is none.
//
// A Go/Helm template directive parses as a flow mapping nested in another,
// so yaml.v4 doesn't refuse it: decoding into map[string]any fails with a
// %#v dump that never mentions templating, and a *yaml.Node accepts it (see
// rejectMappingKeys). Quoted directives (`name: "{{ .Values.x }}"`) are
// valid YAML and excluded. The scan is per line and ignores quotes spanning
// lines; it only picks the line to report, so a miss costs a line number.
func templateDirectiveLine(data []byte) int {
	for i, line := range bytes.Split(data, []byte("\n")) {
		var quote byte
		for j := 0; j+1 < len(line); j++ {
			switch c := line[j]; {
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '\'' || c == '"':
				quote = c
			case c == '{' && line[j+1] == '{':
				return i + 1
			}
		}
	}
	return 0
}

// rejectMappingKeys fails a document that uses a mapping or sequence as a
// mapping key, directly or through an alias. yaml.v4 already rejects this when
// decoding into map[string]any, which is what makes `get` refuse a chart
// template, but decoding into a *yaml.Node applies no such check. Without this
// an edit would accept a template and write its directive back in YAML's
// explicit-key form, with empty strings for values, over the original (#151).
// So the node path and the map path refuse the same input.
func rejectMappingKeys(n *yaml.Node, data []byte) error {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			target := k
			if k.Kind == yaml.AliasNode && k.Alias != nil {
				target = k.Alias
			}
			if target.Kind == yaml.MappingNode || target.Kind == yaml.SequenceNode {
				return parseErr(fmt.Errorf("parsing YAML: %s", describeMappingKey(k.Line, data)))
			}
		}
	}
	for _, c := range n.Content {
		if err := rejectMappingKeys(c, data); err != nil {
			return err
		}
	}
	return nil
}

// describeMappingKey names the template as the cause when the offending line
// holds a directive, and otherwise states the general rule — a mapping key
// that is itself a collection is legal YAML but not something this tool edits.
func describeMappingKey(line int, data []byte) string {
	if tl := templateDirectiveLine(data); tl > 0 {
		return fmt.Sprintf("line %d: {{ ... }} template directive, not plain YAML; render the template first (e.g. `helm template`) or edit the chart's values.yaml", tl)
	}
	return fmt.Sprintf("line %d: a mapping or sequence used as a mapping key is not supported", line)
}

// explainParseError replaces yaml.v4's message when the real cause is a
// template directive or an unsupported "%YAML" version: yaml.v4's own text for
// the version ("found incompatible YAML document") doesn't say which directive
// it means, and a template fails at the map-key check or as a syntax error on
// the directive's own line. Gated on exactly those, because yaml.v4 puts a line
// on every error: an ordinary syntax error elsewhere in a file that also
// contains either keeps its own message and position.
func explainParseError(data []byte, err error) error {
	msg := err.Error()
	if strings.Contains(msg, "found incompatible YAML document") {
		if d, ok := unreadableVersionDirective(data); ok {
			return parseErr(fmt.Errorf("parsing YAML: line %d: %%YAML %s directive; yaymlq reads YAML 1.x from 1.1 up — remove the directive or change it to \"%%YAML 1.2\"", d.line, d.version))
		}
	}
	if tl := templateDirectiveLine(data); tl > 0 {
		line, _ := lineInMessageOf(msg)
		if line == tl || strings.Contains(msg, "as a map key") {
			return parseErr(fmt.Errorf("parsing YAML: line %d: {{ ... }} template directive, not plain YAML; render the template first (e.g. `helm template`) or query the chart's values.yaml", tl))
		}
	}
	return parseErr(fmt.Errorf("parsing YAML: %w", err))
}
