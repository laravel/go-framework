// Command modelgen generates typed model fields from Go source.
package main

import (
	"flag"
	"fmt"
	"go/build"
	"os"
	"strings"
)

func main() {
	dir := flag.String("dir", ".", "package directory")
	name := flag.String("model", "", "generate only this model")
	check := flag.Bool("check", false, "check generated files without changing them")
	tags := flag.String("tags", "", "comma-separated build tags")
	flag.Parse()
	if flag.NArg() != 0 {
		_, _ = fmt.Fprintln(os.Stderr, "modelgen: unexpected arguments")
		flag.Usage()
		os.Exit(2)
	}
	if *tags != "" {
		build.Default.BuildTags = strings.Split(*tags, ",")
	}
	if err := generate(*dir, *name, *check); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "modelgen:", err)
		os.Exit(1)
	}
}
