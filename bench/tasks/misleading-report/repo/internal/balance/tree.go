package balance

import (
	"sort"
	"strings"

	"example.com/ledger/internal/model"
)

// Node is one account in the account tree. Its totals include those of all
// the accounts below it.
type Node struct {
	// Name is the last level of the account name, Full the whole of it.
	Name, Full string
	// Depth is 0 for top-level accounts.
	Depth    int
	Postings int
	Amount   model.Amount
	Children []*Node
}

// Tree builds the account tree from per-account totals: the postings of
// "expenses:food" count in "expenses:food" and in "expenses". It returns
// the top-level accounts, each level sorted by name.
func Tree(totals []Total) []*Node {
	root := &Node{}
	for _, tot := range totals {
		n := root
		levels := strings.Split(tot.Account, ":")
		for i, name := range levels {
			n = n.child(name, strings.Join(levels[:i+1], ":"), i)
			n.Postings += tot.Postings
			n.Amount += tot.Amount
		}
	}
	root.sort()
	return root.Children
}

func (n *Node) child(name, full string, depth int) *Node {
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	c := &Node{Name: name, Full: full, Depth: depth}
	n.Children = append(n.Children, c)
	return c
}

func (n *Node) sort() {
	sort.Slice(n.Children, func(i, j int) bool { return n.Children[i].Name < n.Children[j].Name })
	for _, c := range n.Children {
		c.sort()
	}
}

// Flatten lists the nodes depth first, parents before their children,
// leaving out nodes deeper than maxDepth levels (0 means no limit).
func Flatten(nodes []*Node, maxDepth int) []*Node {
	var out []*Node
	var walk func([]*Node)
	walk = func(ns []*Node) {
		for _, n := range ns {
			if maxDepth > 0 && n.Depth >= maxDepth {
				continue
			}
			out = append(out, n)
			walk(n.Children)
		}
	}
	walk(nodes)
	return out
}
