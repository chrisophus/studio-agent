#!/usr/bin/env bash
# A word-counting command without a -lines flag.
source "$(dirname "$0")/../lib.sh"
cd "$1"
init
cat > go.mod <<'GO'
module example.com/count

go 1.21
GO
cat > main.go <<'GO'
// count prints how many words its standard input holds.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "count:", err)
		os.Exit(2)
	}
}

// run parses args, reads in and prints the count to out.
func run(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("count", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	n, err := words(in)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, n)
	return err
}

// words counts the words in r.
func words(r io.Reader) (int, error) {
	sc := bufio.NewScanner(r)
	sc.Split(bufio.ScanWords)
	n := 0
	for sc.Scan() {
		n++
	}
	return n, sc.Err()
}
GO
cat > main_test.go <<'GO'
package main

import (
	"strings"
	"testing"
)

func TestCountsWords(t *testing.T) {
	var out strings.Builder
	if err := run(nil, strings.NewReader("one two\nthree\n"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "3\n" {
		t.Errorf("output %q, want %q", out.String(), "3\n")
	}
}

func TestRejectsArguments(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"file.txt"}, strings.NewReader(""), &out); err == nil {
		t.Error("an argument was accepted")
	}
}
GO
commit "count: count words"
