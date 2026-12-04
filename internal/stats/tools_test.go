package stats

import (
	"reflect"
	"testing"
)

func TestToolNames(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want []string
	}{
		{"ls -la", nil},
		{"gorefactor --help", []string{"gorefactor"}},
		{"cd x && gorefactor move --from a.go b.go | head", []string{"gorefactor"}},
		{"studio-agent edit main.go <<'EOF'\nold\n=======\nnew\nEOF", []string{"studio-agent edit"}},
		{"/usr/bin/studio-agent sub -tier cheap 'do it'; GOFLAGS=-v redline run; tsrefactor x", []string{"studio-agent sub", "redline", "tsrefactor"}},
		{"studio-agent stats", nil},
		{"echo gorefactor; grep gorefactor f", nil},
		{"studio-agent edit f.go <<'EOF'\nold\ngh pr view\nredline run\n=======\ngorefactor x\nEOF\ngh pr list", []string{"studio-agent edit", "gh"}},
		{"git commit -m 'fix; gh pr x\nredline run'", nil},
		{"echo \"a \\\" ; gh x\" && redline run", []string{"redline"}},
		{"for f in *.go; do gorefactor rename $f; done", []string{"gorefactor"}},
		{"if true; then redline run; fi", []string{"redline"}},
		{"time gorefactor x; ls | xargs -n1 gorefactor y; sudo -E gh z", []string{"gorefactor", "gorefactor", "gh"}},
		{"cat <<-X\n\tgh a\n\tX\nredline run", []string{"redline"}},
	} {
		if got := ToolNames(c.cmd); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.cmd, got, c.want)
		}
	}
}

func TestToolNamesContinuationAndHereString(t *testing.T) {
	got := ToolNames("redline run && \\\n  gh pr list\ngrep x <<< \"$out\"\ngorefactor format")
	want := []string{"redline", "gh", "gorefactor"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
