// Command genlib writes the demo library used by E2E tests and manual checks:
//
//	go run ./internal/testmedia/genlib /path/to/dir
package main

import (
	"fmt"
	"os"

	"memories/internal/testmedia"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: genlib DIR")
		os.Exit(2)
	}
	n, err := testmedia.SampleLibrary(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("wrote %d files to %s\n", n, os.Args[1])
}
