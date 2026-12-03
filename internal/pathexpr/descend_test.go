package pathexpr_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
)

// TestParseDescend is #174's grammar: `**` is a segment that spans levels
// rather than one level, allowed leading and interior.
func TestParseDescend(t *testing.T) {
	for _, tc := range []struct {
		expr string
		want []pathexpr.Segment
	}{
		{"**", []pathexpr.Segment{{IsDescend: true}}},
		{"**.image", []pathexpr.Segment{{IsDescend: true}, {Key: "image"}}},
		{".**.image", []pathexpr.Segment{{IsDescend: true}, {Key: "image"}}},
		{"spec.**.image", []pathexpr.Segment{{Key: "spec"}, {IsDescend: true}, {Key: "image"}}},
		{"spec.**", []pathexpr.Segment{{Key: "spec"}, {IsDescend: true}}},
		{"**.containers[0].image", []pathexpr.Segment{
			{IsDescend: true}, {Key: "containers"}, {Index: 0, IsIndex: true}, {Key: "image"},
		}},
		// One star is still one level, and three is just a key.
		{"*", []pathexpr.Segment{{IsWildcard: true}}},
		{"***", []pathexpr.Segment{{Key: "***"}}},
	} {
		got, err := pathexpr.Parse(tc.expr)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.expr, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Parse(%q) = %+v, want %+v", tc.expr, got, tc.want)
		}
	}
}

func TestDescendSegmentString(t *testing.T) {
	if got := (pathexpr.Segment{IsDescend: true}).String(); got != "**" {
		t.Errorf("String() = %q, want %q", got, "**")
	}
}

// TestFormatDescendRoundTrips: Parse(Format(segs)) == segs is the property
// `get --paths` depends on, and `**` has to hold it like every other segment.
func TestFormatDescendRoundTrips(t *testing.T) {
	for _, segs := range [][]pathexpr.Segment{
		{{IsDescend: true}},
		{{IsDescend: true}, {Key: "image"}},
		{{Key: "spec"}, {IsDescend: true}, {Key: "image"}},
		{{IsDescend: true}, {Index: 2, IsIndex: true}},
	} {
		text := pathexpr.Format(segs)
		back, err := pathexpr.Parse(text)
		if err != nil {
			t.Errorf("Parse(Format(%+v) = %q): %v", segs, text, err)
			continue
		}
		if !reflect.DeepEqual(back, segs) {
			t.Errorf("round trip of %q: got %+v, want %+v", text, back, segs)
		}
	}
}

// TestLiteralDoubleStarKeyIsQuoted is the breaking half of #174, and the
// reason the change isn't purely additive. A key literally named `**` is
// legal YAML and was addressable bare before this; now that `**` is a token,
// Format has to quote it or a rendered path means something else entirely to
// whatever reads it back — the same seam #157 and #158 were about, one level
// up: not truncated, re-interpreted.
func TestLiteralDoubleStarKeyIsQuoted(t *testing.T) {
	segs := []pathexpr.Segment{{Key: "**"}, {Key: "image"}}
	text := pathexpr.Format(segs)
	if text == "**.image" {
		t.Fatalf("Format rendered a literal ** key as the descent token: %q", text)
	}
	back, err := pathexpr.Parse(text)
	if err != nil {
		t.Fatalf("Parse(%q): %v", text, err)
	}
	if !reflect.DeepEqual(back, segs) {
		t.Errorf("round trip of %q: got %+v, want %+v", text, back, segs)
	}
}

// TestBracketedDescendIsASyntaxError: `[**]` has no meaning, and guessing one
// would be a second spelling to keep in step with the first.
func TestBracketedDescendIsASyntaxError(t *testing.T) {
	_, err := pathexpr.Parse("a[**]")
	if err == nil {
		t.Fatal("want a syntax error for a[**]")
	}
	var se *pathexpr.SyntaxError
	if !errors.As(err, &se) {
		t.Errorf("error %v is not a *pathexpr.SyntaxError", err)
	}
}
