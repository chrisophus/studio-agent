package main

import (
	"strings"
	"testing"
)

func TestMermaidBlocksAreDrawnAsDiagrams(t *testing.T) {
	flow := "```mermaid\ngraph TD\n  A[prompt] --> B{related?}\n  B -->|yes| C[keep context]\n  B -->|no| D[summarize]\n```"
	seq := "```mermaid\nsequenceDiagram\n  User->>TUI: hello\n  TUI-->>User: hi\n```"
	for name, src := range map[string]string{"flowchart": flow, "sequence": seq} {
		out := drawMermaid("before\n\n"+src+"\n\nafter", 80)
		if strings.Contains(out, "mermaid") || strings.Contains(out, "-->") || !strings.Contains(out, "┌") || !strings.Contains(out, "before") || !strings.Contains(out, "after") {
			t.Errorf("%s not drawn:\n%s", name, out)
		}
	}
}

func TestMermaidFallsBackToSource(t *testing.T) {
	for name, src := range map[string]string{
		"not a diagram": "```mermaid\nthis is not a diagram at all\n```",
		"unclosed":      "```mermaid\ngraph TD\n  A --> B\n",
		"other fence":   "```go\ngraph TD\n  A --> B\n```",
	} {
		if out := drawMermaid(src, 80); out != src {
			t.Errorf("%s changed:\n%s", name, out)
		}
	}
}

func TestMermaidTooWideForTheTerminalStaysSource(t *testing.T) {
	src := "```mermaid\ngraph LR\n  A[first long step] --> B[second long step] --> C[third long step] --> D[fourth long step]\n```"
	if out := drawMermaid(src, 40); out != src {
		t.Errorf("a diagram wider than the terminal was drawn:\n%s", out)
	}
	if out := drawMermaid(src, 200); out == src {
		t.Errorf("a diagram that fits was not drawn")
	}
}

func TestMermaidDiagramShowsInTheRenderedReply(t *testing.T) {
	var d mdRenderer
	out := d.render("Here:\n\n```mermaid\ngraph LR\n  A[one] --> B[two]\n```\n", 80)
	if !strings.Contains(out, "one") || !strings.Contains(out, "┌") || strings.Contains(out, "mermaid") {
		t.Errorf("reply:\n%s", out)
	}
}

func TestMermaidInsideALongerFenceStaysSource(t *testing.T) {
	text := "````markdown\n```mermaid\ngraph LR\n  A --> B\n```\n````"
	if got := drawMermaid(text, 80); got != text {
		t.Fatalf("a mermaid fence inside another block was changed:\n%s", got)
	}
}

func TestMermaidWithCRLFIsDrawn(t *testing.T) {
	text := "```mermaid\r\ngraph LR\r\n  A --> B\r\n```\r\n"
	if got := drawMermaid(text, 80); strings.Contains(got, "mermaid") {
		t.Fatalf("CRLF block was not drawn:\n%s", got)
	}
}
