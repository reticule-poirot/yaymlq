package cmd

import (
	"fmt"
	"strings"
	"testing"
)

// BenchmarkCLI times whole commands over a 500-service file: a read, and
// edits that splice into the original text. The scaling tests catch work
// that grows faster than the input; these catch a constant slowdown.
// Compare a branch with main using benchstat; see make bench.
func BenchmarkCLI(b *testing.B) {
	in := benchServices(500)
	for _, bc := range []struct {
		name string
		args []string
	}{
		{"get", []string{".services.svc250.image"}},
		{"set", []string{"set", ".services.svc250.image", "app:new"}},
		{"append", []string{"append", ".services.svc250.ports", "9000:80"}},
		{"delete", []string{"delete", ".services.svc250.environment"}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			for b.Loop() {
				if _, err := execute(b, in, bc.args...); err != nil {
					b.Fatalf("%v: %v", bc.args, err)
				}
			}
		})
	}
}

// benchServices returns a compose-like file with n services, each with a
// comment, a list and a nested mapping, so an edit has text to keep around it.
func benchServices(n int) string {
	var sb strings.Builder
	sb.WriteString("# generated for benchmarks\nservices:\n")
	for i := range n {
		fmt.Fprintf(&sb, "  svc%d:\n    image: app:%d # pinned\n    ports:\n      - \"%d:80\"\n    environment:\n      LEVEL: info\n\n", i, i, 8000+i)
	}
	return sb.String()
}
