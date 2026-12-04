package cmd

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// plainBool hides a bool flag's IsBoolFlag method from pflag, which since
// v1.1.0 prints such a flag as --name[=true|false] in help (#444). Only
// Value's own methods are promoted, so pflag formats it as v1.0.10 did: the
// type is still "bool", and NoOptDefVal, set to "true" when the flag was
// registered, still lets the flag stand alone on the command line.
type plainBool struct{ pflag.Value }

// tidyFlagHelp wraps root's usage function, which help prints through too,
// so that by the time pflag formats a command's flags every bool flag is a
// plainBool and --max-bytes shows its default as 64 MiB (#444). It runs only
// when usage is printed, after the flags are parsed. schema reads a fresh
// command, so it still reports the default as a number.
func tidyFlagHelp(root *cobra.Command) {
	usage := root.UsageFunc()
	maxBytes := strconv.FormatInt(defaultMaxBytes, 10)
	root.SetUsageFunc(func(c *cobra.Command) error {
		for p := c; p != nil; p = p.Parent() {
			for _, fs := range []*pflag.FlagSet{p.Flags(), p.PersistentFlags()} {
				fs.VisitAll(func(f *pflag.Flag) {
					if _, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && f.Value.Type() == "bool" {
						f.Value = plainBool{f.Value}
					}
					if f.Name == "max-bytes" && f.DefValue == maxBytes {
						f.DefValue = fmt.Sprintf("%d MiB", defaultMaxBytes>>20)
					}
				})
			}
		}
		return usage(c)
	})
}
