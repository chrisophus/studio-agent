// Command ledger prints reports from a plain-text journal.
//
//	ledger balance [-depth N] [-begin DATE] [-end DATE] FILE
//	ledger register [-account NAME] [-begin DATE] [-end DATE] FILE
package main

import (
	"fmt"
	"io"
	"os"

	"example.com/ledger/internal/journal"
	"example.com/ledger/internal/model"
	"example.com/ledger/internal/report"
)

const usage = `usage:
  ledger balance [-depth N] [-begin DATE] [-end DATE] FILE
  ledger register [-account NAME] [-begin DATE] [-end DATE] FILE
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the whole command; it returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, args := args[0], args[1:]
	opts, err := parseFlags(cmd, args, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "ledger: %v\n", err)
		fmt.Fprint(stderr, usage)
		return 2
	}
	txns, err := load(opts.file)
	if err != nil {
		fmt.Fprintf(stderr, "ledger: %v\n", err)
		return 1
	}
	switch cmd {
	case "balance":
		err = report.Balance(stdout, txns, report.BalanceOptions{Depth: opts.depth, Range: opts.dates})
	case "register":
		err = report.Register(stdout, txns, report.RegisterOptions{Account: opts.account, Range: opts.dates})
	}
	if err != nil {
		fmt.Fprintf(stderr, "ledger: %v\n", err)
		return 1
	}
	return 0
}

func load(file string) ([]model.Transaction, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	txns, err := journal.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return txns, nil
}
