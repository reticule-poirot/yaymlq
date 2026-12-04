package cmd

import "testing"

// TestSetKeepsQuoteStyleInOutput is #446 end to end: the replaced scalar's
// quotes survive the splice, and the rest of the line is untouched.
func TestSetKeepsQuoteStyleInOutput(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		args     []string
		want     string
	}{
		{"single quotes", "image: 'postgres:16' # pinned\n", []string{".image", "postgres:17"}, "image: 'postgres:17' # pinned\n"},
		{"double quotes", "name: \"web\"\n", []string{".name", "api"}, "name: \"api\"\n"},
		{"plain stays plain", "image: postgres:16\n", []string{".image", "postgres:17"}, "image: postgres:17\n"},
		{"number stays a number", "port: '8080'\n", []string{".port", "9090"}, "port: 9090\n"},
		{"in a flow mapping", "db: {image: 'pg:16'}\n", []string{".db.image", "pg:17"}, "db: {image: 'pg:17'}\n"},
		{"in a list", "- 'a'\n- 'b'\n", []string{"[1]", "c"}, "- 'a'\n- 'c'\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := execute(t, tc.in, append([]string{"set"}, tc.args...)...)
			if err != nil {
				t.Fatalf("set %v: %v", tc.args, err)
			}
			if got != tc.want {
				t.Errorf("set %v: got %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}
