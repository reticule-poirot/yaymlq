package pathexpr_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
)

func TestParse(t *testing.T) {
	tests := []struct {
		expr string
		want []pathexpr.Segment
	}{
		{"", nil},
		{".", nil},
		{"a.b", []pathexpr.Segment{{Key: "a"}, {Key: "b"}}},
		{".a.b", []pathexpr.Segment{{Key: "a"}, {Key: "b"}}},
		{"a[0].b", []pathexpr.Segment{{Key: "a"}, {Index: 0, IsIndex: true}, {Key: "b"}}},
		{"a[0]b", []pathexpr.Segment{{Key: "a"}, {Index: 0, IsIndex: true}, {Key: "b"}}},
		{"a.2", []pathexpr.Segment{{Key: "a"}, {Index: 2, IsIndex: true}}},
		{"a[-1]", []pathexpr.Segment{{Key: "a"}, {Index: -1, IsIndex: true}}},
		{"a.*.b", []pathexpr.Segment{{Key: "a"}, {IsWildcard: true}, {Key: "b"}}},
		{"a[].b", []pathexpr.Segment{{Key: "a"}, {IsWildcard: true}, {Key: "b"}}},
		{"a[*]", []pathexpr.Segment{{Key: "a"}, {IsWildcard: true}}},
		{`"a.b".c`, []pathexpr.Segment{{Key: "a.b"}, {Key: "c"}}},
		{`"*"`, []pathexpr.Segment{{Key: "*"}}},
		{`"7"`, []pathexpr.Segment{{Key: "7"}}},
	}
	for _, tc := range tests {
		got, err := pathexpr.Parse(tc.expr)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.expr, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("Parse(%q) = %#v, want %#v", tc.expr, got, tc.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, expr := range []string{"a[", "a[x]", `"unterminated`, "a[1", "\xd9", "a.\xff.b", `"a\`} {
		if _, err := pathexpr.Parse(expr); err == nil {
			t.Errorf("Parse(%q): expected error", expr)
		}
	}
}

// TestParseTrailingBackslashInsideAQuotedKey: a backslash with nothing
// after it to escape, inside an open quote, is its own message
// ("ends with a trailing backslash") — distinct from an unterminated quote
// with no backslash involved at all.
func TestParseTrailingBackslashInsideAQuotedKey(t *testing.T) {
	_, err := pathexpr.Parse(`"a\`)
	if err == nil {
		t.Fatal("got nil, want an error")
	}
	if !strings.Contains(err.Error(), "trailing backslash") {
		t.Errorf("got %q, want it to mention the trailing backslash", err)
	}
	var se *pathexpr.SyntaxError
	if !errors.As(err, &se) {
		t.Errorf("got %T, want a *pathexpr.SyntaxError", err)
	}
}

func TestParseErrorsAreSyntaxErrors(t *testing.T) {
	for _, expr := range []string{"a[", "a[x]", `"unterminated`, "a[1", "\xd9", "a.\xff.b"} {
		_, err := pathexpr.Parse(expr)
		var se *pathexpr.SyntaxError
		if !errors.As(err, &se) {
			t.Errorf("Parse(%q): error %v is not a *pathexpr.SyntaxError", expr, err)
		}
	}
}

func TestFormat(t *testing.T) {
	segs, _ := pathexpr.Parse("a.b[2].c")
	if got := pathexpr.Format(segs); got != "a.b[2].c" {
		t.Errorf("Format = %q, want %q", got, "a.b[2].c")
	}
	if got := pathexpr.Format(nil); got != "." {
		t.Errorf("Format(nil) = %q, want %q", got, ".")
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"", ".", "a.b.c", "a[0].b", "a.*.b", "a[].b", `"a.b".c`, "[-1]", "a[", `'x`, `""`,
		// #174's token, and the key it collides with: `**` must round-trip
		// as a descent, `"**"` as a key, and the two must not converge.
		"**", "**.b", "a.**.b", "a.**", `"**"`, `"**".b`, "***", "*.**",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, expr string) {
		segs, err := pathexpr.Parse(expr)
		if err != nil {
			return
		}
		if len(segs) > len(expr)+1 {
			t.Fatalf("Parse(%q) produced %d segments, more than the input length", expr, len(segs))
		}
		for _, s := range segs {
			if s.IsWildcard && (s.IsIndex || s.Key != "" || s.IsDescend) {
				t.Fatalf("Parse(%q) produced a malformed wildcard segment: %#v", expr, s)
			}
			if s.IsDescend && (s.IsIndex || s.Key != "" || s.IsWildcard) {
				t.Fatalf("Parse(%q) produced a malformed descend segment: %#v", expr, s)
			}
		}
		// Format's output is a path expression, so re-parsing it must give
		// the same trail back — the property `get --paths` depends on to
		// feed its output into `apply`.
		again, err := pathexpr.Parse(pathexpr.Format(segs))
		if err != nil {
			t.Fatalf("Parse(Format(Parse(%q)) = %q): %v", expr, pathexpr.Format(segs), err)
		}
		if !slices.Equal(again, segs) {
			t.Fatalf("Parse(%q) = %#v, but round trip through Format(%q) = %#v", expr, segs, pathexpr.Format(segs), again)
		}
	})
}

// TestFormatQuotesAmbiguousKeys pins the cases where a key's literal text
// would re-parse as something other than that key: a dot or bracket splits
// it into several segments, a bare `*` becomes a wildcard, a bare number
// becomes an index, and surrounding whitespace is trimmed away.
func TestFormatQuotesAmbiguousKeys(t *testing.T) {
	tests := []struct {
		name string
		segs []pathexpr.Segment
		want string
	}{
		{"dot in key", []pathexpr.Segment{{Key: "a.b"}, {Key: "c"}}, `"a.b".c`},
		{"bracket in key", []pathexpr.Segment{{Key: "a[0]"}}, `"a[0]"`},
		{"star as key", []pathexpr.Segment{{Key: "*"}}, `"*"`},
		{"number as key", []pathexpr.Segment{{Key: "7"}}, `"7"`},
		{"negative number as key", []pathexpr.Segment{{Key: "-1"}}, `"-1"`},
		{"empty key", []pathexpr.Segment{{Key: "a"}, {Key: ""}}, `a.""`},
		{"padded key", []pathexpr.Segment{{Key: " a "}}, `" a "`},
		{"interior space", []pathexpr.Segment{{Key: "two words"}}, `"two words"`},
		// A path is consumed line by line and word by word — an apply
		// script splits on " = ", xargs on whitespace — so any whitespace
		// in a key is quoted, not just the kind Parse itself would trim.
		// TestFormatEscapesWhatItMustQuote covers the whitespace that is
		// also escaped (tab, newline, carriage return).
		{"apply's separator", []pathexpr.Segment{{Key: "a = b"}}, `"a = b"`},
		{"bare equals", []pathexpr.Segment{{Key: "a=b"}}, `"a=b"`},
		// An apply script may start an op with --doc N, so a key spelled
		// like a flag has to be quoted or the script reads it as one.
		{"flag-like key", []pathexpr.Segment{{Key: "--doc"}}, `"--doc"`},
		{"only a leading double dash matters", []pathexpr.Segment{{Key: "-x"}}, "-x"},
		{"key that is only an equals", []pathexpr.Segment{{Key: "="}}, `"="`},
		{"double quote in key", []pathexpr.Segment{{Key: `say "hi"`}}, `'say "hi"'`},
		{"single quote in key", []pathexpr.Segment{{Key: "it's"}}, `"it's"`},
		{"plain key needs nothing", []pathexpr.Segment{{Key: "plain"}, {Index: 2, IsIndex: true}}, "plain[2]"},
		{"wildcard segment is not a key", []pathexpr.Segment{{Key: "a"}, {IsWildcard: true}}, "a.*"},
	}
	for _, tc := range tests {
		if got := pathexpr.Format(tc.segs); got != tc.want {
			t.Errorf("%s: Format = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestFormatRoundTripsThroughParse is the property --paths depends on:
// feeding Format's output back to Parse has to give the same trail back,
// or a path list can't be fed to `apply`.
//
// Since #157 there is nothing to exclude: escapes inside a quoted segment
// mean every key can be rendered and read back, line breaks and both quote
// characters included.
func TestFormatRoundTripsThroughParse(t *testing.T) {
	trails := [][]pathexpr.Segment{
		{{Key: "a"}, {Key: "b"}},
		{{Key: "a.b"}, {Key: "c"}},
		{{Key: "jobs"}, {Key: "test"}, {Key: "steps"}, {Index: 1, IsIndex: true}, {Key: "with"}, {Key: "go-version"}},
		{{Key: "*"}},
		{{Key: "7"}, {Index: 0, IsIndex: true}},
		{{Key: " a "}},
		{{Key: "a = b"}, {Key: "c"}},
		{{Key: "a=b"}},
		{{Key: "--doc"}, {Key: "b"}},
		{{Key: "two words"}},
		{{Key: ""}},
		{{Key: `say "hi"`}},
		{{Key: "it's"}},
		{{Key: `it's "both"`}},
		{{Key: "a\nb"}},
		{{Key: `back\slash`}},
		{{Key: "a"}, {Index: -1, IsIndex: true}},
	}
	for _, want := range trails {
		expr := pathexpr.Format(want)
		got, err := pathexpr.Parse(expr)
		if err != nil {
			t.Errorf("Parse(Format(%#v) = %q): %v", want, expr, err)
			continue
		}
		if !slices.Equal(got, want) {
			t.Errorf("round trip of %#v through %q = %#v", want, expr, got)
		}
	}
}

// TestParseEscapesInsideQuotes: a quoted run ends at the first matching quote
// character, which left a key holding that character — or a newline, which
// can't be written on one line — unaddressable. A backslash inside a quoted
// run now escapes the next character.
func TestParseEscapesInsideQuotes(t *testing.T) {
	tests := []struct {
		name, expr string
		want       []pathexpr.Segment
	}{
		{"escaped double quote", `"say \"hi\""`, []pathexpr.Segment{{Key: `say "hi"`}}},
		{"escaped single quote", `'it\'s'`, []pathexpr.Segment{{Key: "it's"}}},
		{"both quote characters", `"it's \"fine\""`, []pathexpr.Segment{{Key: `it's "fine"`}}},
		{"newline", `"a\nb"`, []pathexpr.Segment{{Key: "a\nb"}}},
		{"tab", `"a\tb"`, []pathexpr.Segment{{Key: "a\tb"}}},
		{"carriage return", `"a\rb"`, []pathexpr.Segment{{Key: "a\rb"}}},
		{"literal backslash", `"a\\b"`, []pathexpr.Segment{{Key: `a\b`}}},
		{"escape then more segments", `"a\nb".c`, []pathexpr.Segment{{Key: "a\nb"}, {Key: "c"}}},
		{"the other quote needs no escape", `"it's"`, []pathexpr.Segment{{Key: "it's"}}},
	}
	for _, tc := range tests {
		got, err := pathexpr.Parse(tc.expr)
		if err != nil {
			t.Errorf("%s: Parse(%q): %v", tc.name, tc.expr, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: Parse(%q) = %#v, want %#v", tc.name, tc.expr, got, tc.want)
		}
	}
}

// TestParseUnknownEscapeIsASyntaxError: an unrecognised escape is refused
// rather than silently dropping the backslash. This is the breaking half of
// the change — `"a\b"` used to mean the literal three characters — and
// failing loudly is the point: the alternative is a path that quietly
// resolves somewhere else.
func TestParseUnknownEscapeIsASyntaxError(t *testing.T) {
	for _, expr := range []string{`"a\b"`, `"a\ "`, `"\x41"`, `"trailing\"`} {
		_, err := pathexpr.Parse(expr)
		var se *pathexpr.SyntaxError
		if !errors.As(err, &se) {
			t.Errorf("Parse(%q): got %v, want a *pathexpr.SyntaxError", expr, err)
		}
	}
}

// TestParseUnknownEscapeNamesIt: the message quotes the escape as written,
// not a neighbouring character.
func TestParseUnknownEscapeNamesIt(t *testing.T) {
	_, err := pathexpr.Parse(`"a\q"`)
	if err == nil || !strings.Contains(err.Error(), `unknown escape "\q"`) {
		t.Errorf(`got %v, want the escape "\q" named`, err)
	}
}

// TestParseBackslashOutsideQuotesIsLiteral: escapes are a quoted-run feature
// only, so an unquoted key holding a backslash keeps working unchanged.
func TestParseBackslashOutsideQuotesIsLiteral(t *testing.T) {
	got, err := pathexpr.Parse(`a\b.c`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := []pathexpr.Segment{{Key: `a\b`}, {Key: "c"}}
	if !slices.Equal(got, want) {
		t.Errorf("Parse = %#v, want %#v", got, want)
	}
}

// TestFormatEscapesWhatItMustQuote: the keys that had no representation at
// all now have one, on a single line.
func TestFormatEscapesWhatItMustQuote(t *testing.T) {
	tests := []struct {
		name string
		segs []pathexpr.Segment
		want string
	}{
		{"newline", []pathexpr.Segment{{Key: "a\nb"}}, `"a\nb"`},
		{"tab", []pathexpr.Segment{{Key: "a\tb"}}, `"a\tb"`},
		{"carriage return", []pathexpr.Segment{{Key: "a\rb"}}, `"a\rb"`},
		{"backslash", []pathexpr.Segment{{Key: `a\b`}}, `"a\\b"`},
		{"both quote characters", []pathexpr.Segment{{Key: `it's "fine"`}}, `"it's \"fine\""`},
		// Unchanged from before escapes existed: with only one quote
		// character present, the other one still does the quoting, which
		// reads better than escaping.
		{"double quote only", []pathexpr.Segment{{Key: `say "hi"`}}, `'say "hi"'`},
		{"single quote only", []pathexpr.Segment{{Key: "it's"}}, `"it's"`},
	}
	for _, tc := range tests {
		if got := pathexpr.Format(tc.segs); got != tc.want {
			t.Errorf("%s: Format = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestFormatRoundTripsEveryKey is the property #157 was filed to get: there
// is no longer any key that Format can't render and Parse can't read back.
func TestFormatRoundTripsEveryKey(t *testing.T) {
	for _, key := range []string{
		"a\nb", "a\tb", "a\rb", `a\b`, `it's "fine"`, `"`, `'`, `\`, "\n",
		`a\nb`, `"''"`, "a = b", " ", "",
	} {
		want := []pathexpr.Segment{{Key: key}}
		expr := pathexpr.Format(want)
		if strings.ContainsAny(expr, "\n\r") {
			t.Errorf("Format(%q) = %q, which spans lines", key, expr)
		}
		got, err := pathexpr.Parse(expr)
		if err != nil {
			t.Errorf("Parse(Format(%q) = %q): %v", key, expr, err)
			continue
		}
		if !slices.Equal(got, want) {
			t.Errorf("key %q round-tripped through %q as %#v", key, expr, got)
		}
	}
}

func TestKeyText(t *testing.T) {
	for _, tc := range []struct {
		key  any
		want string
	}{{nil, "null"}, {1, "1"}, {1.0, "1"}, {true, "true"}, {"a", "a"}} {
		if got := pathexpr.KeyText(tc.key); got != tc.want {
			t.Errorf("KeyText(%v) = %q, want %q", tc.key, got, tc.want)
		}
	}
}
