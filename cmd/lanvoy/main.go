// Command lanvoy runs the Lanvoy core.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// version is set at build time by the Makefile.
var version = "dev"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "lanvoy:", err)
		os.Exit(2)
	}
}

// run carries out the command named in args and writes its output to stdout.
func run(args []string, stdout io.Writer) error {
	if len(args) != 1 || args[0] != "version" {
		return errors.New("usage: lanvoy version")
	}
	_, err := fmt.Fprintln(stdout, version)
	return err
}
