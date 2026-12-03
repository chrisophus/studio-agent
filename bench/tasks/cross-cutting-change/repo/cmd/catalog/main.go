// Command catalog answers questions about a catalogue file.
//
//	catalog -f FILE get KEY
//	catalog -f FILE quote KEY QTY
//	catalog -f FILE report FORMAT KEY...
//	catalog -f FILE low THRESHOLD KEY...
//	catalog -f FILE order KEY=QTY...
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"example.com/catalog/internal/cache"
	"example.com/catalog/internal/filestore"
	"example.com/catalog/inventory"
	"example.com/catalog/order"
	"example.com/catalog/pricing"
	"example.com/catalog/report"
)

func main() {
	file := flag.String("f", "catalog.tsv", "catalogue `file`")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: catalog -f FILE get|quote|report|low|order ...")
		os.Exit(2)
	}
	s := cache.New(filestore.New(*file))
	if err := run(s, args[0], args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "catalog:", err)
		os.Exit(1)
	}
}

func run(s *cache.Cache, cmd string, args []string) error {
	switch cmd {
	case "get":
		if len(args) != 1 {
			return fmt.Errorf("get takes one key")
		}
		r, err := s.Lookup(args[0])
		if err != nil {
			return err
		}
		fmt.Printf("%s\t%s\t%d\t%d\n", r.Key, r.Name, r.Price, r.Qty)
	case "quote":
		if len(args) != 2 {
			return fmt.Errorf("quote takes a key and a quantity")
		}
		qty, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		p, err := pricing.Quote(s, args[0], qty)
		if err != nil {
			return err
		}
		fmt.Println(p)
	case "report":
		if len(args) < 1 {
			return fmt.Errorf("report takes a format and keys")
		}
		out, err := report.Render(s, args[0], args[1:])
		if err != nil {
			return err
		}
		fmt.Print(out)
	case "low":
		if len(args) < 1 {
			return fmt.Errorf("low takes a threshold and keys")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return err
		}
		low, err := inventory.LowStock(s, args[1:], n)
		if err != nil {
			return err
		}
		fmt.Println(strings.Join(low, " "))
	case "order":
		b := order.NewBuilder(s)
		for _, a := range args {
			key, q, ok := strings.Cut(a, "=")
			if !ok {
				return fmt.Errorf("order line %q is not KEY=QTY", a)
			}
			qty, err := strconv.Atoi(q)
			if err != nil {
				return err
			}
			if err := b.Add(key, qty); err != nil {
				return err
			}
		}
		o, err := b.Place()
		if err != nil {
			return err
		}
		desc, err := order.Describe(s, o)
		if err != nil {
			return err
		}
		for _, d := range desc {
			fmt.Println(d)
		}
		fmt.Printf("total %d.%02d\n", o.Total/100, o.Total%100)
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
	return nil
}
