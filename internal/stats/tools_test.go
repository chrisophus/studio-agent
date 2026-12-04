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
	} {
		if got := ToolNames(c.cmd); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.cmd, got, c.want)
		}
	}
}
