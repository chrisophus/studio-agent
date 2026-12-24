package main

import (
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// "!cmd" runs the command with no model call, shows its output, and the model
// reads it with the next message.
func TestBangRunsACommandWithNoModelCall(t *testing.T) {
	r := newRig(t, fakellm.Step{Text: "saw it"})
	r.waitConnected()
	r.type_("!echo bang-marker\r")
	r.waitFor("$ echo bang-marker")
	// the command line holds the marker too: wait for the command to end,
	// or the next line is refused while it runs
	r.waitFor("[exit code: 0]")
	if n := r.llm.Requests(); n != 0 {
		t.Fatalf("the model was called %d times for a ! line", n)
	}
	r.type_("what was that\r")
	r.waitFor("saw it")
	msgs := r.llm.Messages(0)
	last := msgs[len(msgs)-1]
	if !strings.Contains(last, "echo bang-marker") || !strings.Contains(last, "what was that") || !strings.Contains(last, `\nbang-marker`) {
		t.Errorf("the model's request lacks the command's output: %s", last)
	}
}

func TestBareBangSaysWhatToType(t *testing.T) {
	r := newRig(t)
	r.waitConnected()
	r.type_("!")
	r.waitFor("❯ !")
	time.Sleep(300 * time.Millisecond)
	r.type_("\r")
	r.waitFor("type a command after !")
	if n := r.llm.Requests(); n != 0 {
		t.Fatalf("the model was called %d times", n)
	}
}

// ctrl+b backgrounds a typed command like any other.
func TestBangCommandCanBeBackgrounded(t *testing.T) {
	r := newRig(t)
	r.waitConnected()
	r.type_("!sleep 30\r")
	r.waitFor("ctrl+b backgrounds it")
	r.type_("\x02")
	r.waitFor("moved 1 running command(s) to the background")
}

// While a turn runs, a ! line is refused and stays in the input.
func TestBangRefusedWhileATurnRuns(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"sleep 30"}})
	r.waitConnected()
	r.type_("go\r")
	r.waitFor("sleep 30")
	r.type_("!echo nope\r")
	r.waitFor("the session is working; run the command when it is done")
	r.type_("\x1b")
	r.waitFor("stopped")
}

// ctrl+c stops a typed command instead of quitting, and a later turn can still
// be stopped with esc (cancelling is reset when the command ends).
func TestCtrlCStopsABangCommand(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"sleep 30"}})
	r.waitConnected()
	r.type_("!sleep 30\r")
	r.waitFor("ctrl+b backgrounds it")
	r.type_("\x03")
	r.waitFor("stopped")
	// Nothing on screen says the stopped command has finished resetting its
	// state (the buffer only grows), so a refused line stays in the input and
	// enter is pressed again until the turn starts.
	r.type_("go-marker")
	deadline := time.Now().Add(15 * time.Second)
	for {
		r.type_("\r")
		time.Sleep(100 * time.Millisecond)
		txt := r.scr.text()
		if i := strings.LastIndex(txt, "go-marker"); i >= 0 && strings.Contains(txt[i:], "sleep 30") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the line was never accepted after the command was stopped:\n%s", tail(txt, 1500))
		}
	}
	r.type_("\x1b")
	r.waitForAfter("go-marker", "stopped")
}
