package cmd

import "testing"

// TestSpliceReachesRareBranches is #448: edits that reach splice branches the
// fidelity corpus missed, found by gremlins (#439). Each runs the splice
// alone, with no re-render behind it, so a span read wrong is a decline here
// rather than an edit that still comes out right. Two sources end without a
// newline, so a scan that runs one byte past its line would read past the
// end of the input.
func TestSpliceReachesRareBranches(t *testing.T) {
	for _, tc := range []struct {
		name, src, verb, expr, arg, want string
	}{
		{
			name: "value behind a verbatim tag",
			src:  "a: !<tag:yaml.org,2002:str> x\nb: 1\n",
			verb: "set", expr: ".a", arg: "y",
			want: "a: y\nb: 1\n",
		},
		{
			name: "verbatim tag after an anchor",
			src:  "a: &x !<tag:yaml.org,2002:str> x\nb: 1\n",
			verb: "set", expr: ".b", arg: "2",
			want: "a: &x !<tag:yaml.org,2002:str> x\nb: 2\n",
		},
		{
			name: "single-quoted value with a '' escape",
			src:  "a: 'it''s'\nb: 1\n",
			verb: "set", expr: ".a", arg: "x",
			want: "a: 'x'\nb: 1\n",
		},
		{
			name: "single-quoted value closing the input",
			src:  "b: 1\na: 'it''s'",
			verb: "set", expr: ".a", arg: "x",
			want: "b: 1\na: 'x'",
		},
		{
			name: "empty document root becomes a mapping",
			src:  "---\n",
			verb: "set", expr: ".a", arg: "1",
			want: "---\na: 1\n",
		},
		{
			name: "spelled-out null root becomes a mapping",
			src:  "~\n",
			verb: "set", expr: ".a", arg: "1",
			want: "a: 1\n",
		},
		{
			name: "null value closing the input becomes a mapping",
			src:  "b: 1\na: ~",
			verb: "set", expr: ".a.c", arg: "1",
			want: "b: 1\na:\n  c: 1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := spliceRun(t, tc.src, 0, tc.verb, tc.expr, tc.arg)
			if err != nil {
				t.Fatalf("%s %s %q over %q: got %v, want it spliced", tc.verb, tc.expr, tc.arg, tc.src, err)
			}
			if string(out) != tc.want {
				t.Errorf("%s %s %q over %q: got %q, want %q", tc.verb, tc.expr, tc.arg, tc.src, out, tc.want)
			}
		})
	}
}
