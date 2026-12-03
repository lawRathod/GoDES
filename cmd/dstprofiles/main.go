package main

import (
	"fmt"
	"os"

	"github.com/lawRathod/GoDES/faults"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "-h" || os.Args[1] == "--help") {
		fmt.Fprintln(os.Stderr, "usage: dstprofiles [--compact]\n\nprints every fault profile and its dose")
		os.Exit(0)
	}
	compact := len(os.Args) > 1 && os.Args[1] == "--compact"
	for _, name := range faults.Profiles() {
		fs, ok := faults.Profile(name)
		if !ok {
			continue
		}
		rendered := faults.Describe(fs)
		if len(rendered) == 0 {
			rendered = []string{"(nothing armed)"}
		}
		if compact {
			for _, r := range rendered {
				fmt.Printf("%s\t%s\n", name, r)
			}
			continue
		}
		for i, r := range rendered {
			if i == 0 {
				fmt.Printf("%s: %s\n", name, r)
				continue
			}
			fmt.Printf("%*s  %s\n", len(name)+1, "", r)
		}
	}
}
