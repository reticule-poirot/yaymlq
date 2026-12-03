package cmd

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// readVerbs returns the commands that read without editing: get and the three
// inspect verbs. --max-suggestions marks a verb that resolves a path,
// --in-place marks an editing one.
func readVerbs() []*cobra.Command {
	var out []*cobra.Command
	for _, c := range conflictCommands() {
		if c.Flags().Lookup("max-suggestions") == nil || c.Flags().Lookup("in-place") != nil {
			continue
		}
		out = append(out, c)
	}
	return out
}

// TestReadVerbsOfferTheSoftMissFlags is #213. -e, -q and --default are the
// three ways to say a miss is expected, and the root verb offered all three
// while keys/len/type offered none — so a script that doesn't know a
// document's shape, which is exactly when it reaches for these verbs, had to
// discard stderr or parse the document twice.
//
// Driven off the live tree, so a fifth read verb inherits the requirement.
func TestReadVerbsOfferTheSoftMissFlags(t *testing.T) {
	seen := 0
	for _, c := range readVerbs() {
		name := commandName(c)
		for _, f := range []string{"exit-status", "quiet", "default"} {
			if c.Flags().Lookup(f) == nil {
				t.Errorf("%s does not offer --%s", name, f)
			}
		}
		seen++
	}
	if seen != 4 {
		t.Errorf("got %d read verbs, want get, keys, len and type", seen)
	}
}

// inspectVerbs is the three verbs built by newInspectCommand, with a path
// that resolves in doc and one that doesn't.
var inspectVerbs = []struct {
	verb string
	hit  string // the output for .meta.tags
}{
	{"keys", "0\n1\n2\n"},
	{"len", "3\n"},
	{"type", "array\n"},
}

func TestInspectQuietHitIsSilentAndSucceeds(t *testing.T) {
	for _, tc := range inspectVerbs {
		t.Run(tc.verb, func(t *testing.T) {
			out, err := execute(t, doc, tc.verb, "-q", ".meta.tags")
			if err != nil {
				t.Fatalf("got %v, want nil error on a match", err)
			}
			if out != "" {
				t.Fatalf("got %q, want no output under -q", out)
			}
		})
	}
}

func TestInspectQuietMissExitsOneSilently(t *testing.T) {
	for _, tc := range inspectVerbs {
		t.Run(tc.verb, func(t *testing.T) {
			out, err := execute(t, doc, tc.verb, "-q", ".meta.missing")
			if out != "" {
				t.Fatalf("got %q, want no output under -q", out)
			}
			var se silentExit
			if !errors.As(err, &se) || se.code != 1 {
				t.Fatalf("got %v, want silentExit{1}", err)
			}
		})
	}
}

func TestInspectExitStatusMissIsSilentExitOne(t *testing.T) {
	for _, tc := range inspectVerbs {
		t.Run(tc.verb, func(t *testing.T) {
			out, err := execute(t, doc, tc.verb, "-e", ".meta.missing")
			if out != "" {
				t.Fatalf("got %q, want no output under -e", out)
			}
			if code := exitCode(err, io.Discard); code != 1 {
				t.Fatalf("got %d (%v), want exit 1", code, err)
			}
		})
	}
}

func TestInspectExitStatusHitStillPrints(t *testing.T) {
	for _, tc := range inspectVerbs {
		t.Run(tc.verb, func(t *testing.T) {
			out, err := execute(t, doc, tc.verb, "-e", ".meta.tags")
			if err != nil {
				t.Fatalf("got %v, want nil error on a match", err)
			}
			if out != tc.hit {
				t.Fatalf("got %q, want %q", out, tc.hit)
			}
		})
	}
}

// TestInspectDefaultIsPrintedAsGivenNotInspected is the decision in #213 that
// needed stating rather than assuming: the default stands in for the answer,
// not for the value the verb would have been handed. `len --default 0`
// answers 0 for a path that isn't there; it does not measure the 0.
func TestInspectDefaultIsPrintedAsGivenNotInspected(t *testing.T) {
	for name, want := range map[string]string{
		"keys": "none\n",
		"len":  "none\n",
		"type": "none\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := execute(t, doc, name, "--default", "none", ".meta.missing")
			if err != nil {
				t.Fatalf("got %v, want a successful run", err)
			}
			if out != want {
				t.Fatalf("got %q, want the default as given (%q)", out, want)
			}
		})
	}
}

// TestInspectDefaultCountsAsAMatch keeps #208's rule for these verbs too:
// asking for a default says a miss is expected and names the answer, so the
// run succeeded and there is nothing left for -e to report.
func TestInspectDefaultCountsAsAMatch(t *testing.T) {
	out, err := execute(t, doc, "len", "-e", "--default", "0", ".meta.missing")
	if err != nil {
		t.Fatalf("got %v, want exit 0 with -e --default", err)
	}
	if out != "0\n" {
		t.Fatalf("got %q, want the default on stdout", out)
	}
}

// TestInspectDefaultFillsPerDocumentUnderAllDocs mirrors get's own case: the
// second document in doc has no meta.tags.
func TestInspectDefaultFillsPerDocumentUnderAllDocs(t *testing.T) {
	out, err := execute(t, doc, "len", "--all-docs", "--default", "0", ".meta.tags")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if out != "3\n0\n" {
		t.Fatalf("got %q, want the length then the default", out)
	}
}

// TestInspectQuietStillFailsOnATypeError holds the line runInspect already
// drew: a path that resolved and then turned out to be the wrong kind of
// thing is a question the verb can't answer, not a missing path, so -q
// doesn't turn it into a quiet exit 1-as-no-match or hide it.
func TestInspectQuietStillFailsOnATypeError(t *testing.T) {
	out, err := execute(t, "flag: true\n", "len", "-q", ".flag")
	if err == nil {
		t.Fatalf("got output %q, want a failure for len of a boolean", out)
	}
	var se silentExit
	if errors.As(err, &se) {
		t.Fatalf("got a silent exit: %v, want the type error reported", err)
	}
	if !strings.Contains(err.Error(), "no length") {
		t.Errorf("got %q, want the type error's message", err)
	}
}

// TestInspectQuietCountsAnEmptyMappingAsAMatch separates "the path resolved
// and there was nothing in it" from "the path didn't resolve". keys of an
// empty mapping emits nothing, which must not read as a miss.
func TestInspectQuietCountsAnEmptyMappingAsAMatch(t *testing.T) {
	out, err := execute(t, "empty: {}\n", "keys", "-q", ".empty")
	if err != nil {
		t.Fatalf("got %v, want exit 0 for a path that resolved", err)
	}
	if out != "" {
		t.Fatalf("got %q, want no output under -q", out)
	}
}

// TestQuietWithDefaultIsAUsageError is #227. --default supplies output and -q
// suppresses it, so together the default was parsed, substituted, counted as a
// match and then discarded, leaving exit 0 whether or not the path was there:
// `yaymlq -q --default false .feature.enabled cfg.yml` reads as "quiet, and
// treat a missing flag as false" and was a check that could never fail.
//
// -e --default is the useful pairing and must keep working. It also always
// exits 0, but it prints, so the caller holds the value — that is #208's whole
// point, and TestInspectDefaultCountsAsAMatch is its guard.
//
// Driven off the live tree, like the flags themselves: a fifth read verb
// inherits the refusal.
func TestQuietWithDefaultIsAUsageError(t *testing.T) {
	for _, c := range readVerbs() {
		name := commandName(c)
		for _, p := range []string{".meta.tags", ".meta.missing"} {
			t.Run(name+p, func(t *testing.T) {
				args := invocation(name, []string{"-q", "--default", "x"}, []string{p})
				out, err := execute(t, doc, args...)
				if code := exitCode(err, io.Discard); code != 3 {
					t.Fatalf("%v: got %d (%v), want exit 3 (usage)", args, code, err)
				}
				if out != "" {
					t.Errorf("%v: got %q, want no output", args, out)
				}
				msg := err.Error()
				if !strings.Contains(msg, "--default") || !strings.Contains(msg, "--quiet") {
					t.Errorf("got %q, want a message naming both flags", msg)
				}
			})
		}
	}
}

func TestInspectBadDefaultValueIsAUsageError(t *testing.T) {
	_, err := execute(t, doc, "len", "--default", "{", ".meta.missing")
	if code := exitCode(err, io.Discard); code != 3 {
		t.Fatalf("got %d (%v), want exit 3 for an unparseable --default", code, err)
	}
}
