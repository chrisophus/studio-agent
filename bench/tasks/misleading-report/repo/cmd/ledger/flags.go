package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"example.com/ledger/internal/balance"
)

// options are the flags and the file of one run.
type options struct {
	depth   int
	account string
	dates   balance.Range
	file    string
}

// parseFlags reads the flags of the subcommand cmd.
func parseFlags(cmd string, args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	begin := fs.String("begin", "", "only transactions on or after this date (YYYY-MM-DD)")
	end := fs.String("end", "", "only transactions before this date (YYYY-MM-DD)")
	switch cmd {
	case "balance":
		fs.IntVar(&o.depth, "depth", 0, "show this many account levels (0: all)")
	case "register":
		fs.StringVar(&o.account, "account", "", "only postings to this account or below it")
	default:
		return o, fmt.Errorf("unknown command %q", cmd)
	}
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() != 1 {
		return o, errors.New("want exactly one journal file")
	}
	o.file = fs.Arg(0)
	if o.depth < 0 {
		return o, errors.New("-depth must not be negative")
	}
	var err error
	if o.dates.Begin, err = flagDate("begin", *begin); err != nil {
		return o, err
	}
	if o.dates.End, err = flagDate("end", *end); err != nil {
		return o, err
	}
	return o, nil
}

func flagDate(name, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		return d, fmt.Errorf("-%s: bad date %q", name, s)
	}
	return d, nil
}
