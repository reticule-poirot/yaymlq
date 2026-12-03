package pathexpr_test

import (
	"fmt"

	"github.com/reticule-poirot/yaymlq/internal/pathexpr"
)

func ExampleParse() {
	segs, _ := pathexpr.Parse(`services[0]."odd.key".*`)
	for _, s := range segs {
		fmt.Printf("%q\n", s.String())
	}
	// Output:
	// "services"
	// "[0]"
	// "odd.key"
	// "*"
}

func ExampleFormat() {
	segs, _ := pathexpr.Parse("a.b.0.c")
	fmt.Println(pathexpr.Format(segs))
	// Output: a.b[0].c
}
