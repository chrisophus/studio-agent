// conffmt reads a conf file on standard input and writes it back in
// canonical form, or reports why it is not valid.
package main

import (
	"fmt"
	"os"

	"example.com/confkit/conf"
)

func main() {
	d, err := conf.Parse(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "conffmt:", err)
		os.Exit(1)
	}
	if err := conf.Write(os.Stdout, d); err != nil {
		fmt.Fprintln(os.Stderr, "conffmt:", err)
		os.Exit(1)
	}
}
