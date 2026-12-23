package stats

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSession(t *testing.T, id string, events []string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"id":"`+id+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(events, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestConfirmReport(t *testing.T) {
	a := writeSession(t, "a", []string{
		// the gate's start note names no command
		`{"type":"confirm","mode":"destructive","decision_model":"m"}`,
		// old format: no p, no flagged-by detail beyond list
		`{"type":"confirm","command":"git branch -D x","flagged":true,"by":"list","reason":"git branch -D deletes a branch that may not be merged","answer":"allow_session"}`,
		`{"type":"confirm","command":"git branch -D y","flagged":true,"by":"list","reason":"git branch -D deletes a branch that may not be merged","answer":"allow_once"}`,
		`{"type":"confirm","command":"git worktree remove w","flagged":true,"by":"list","reason":"rm -r removes w","rule":"rm -r","answer":"reject"}`,
		// model, flagged at the limit and asked for
		`{"type":"confirm","command":"./x","flagged":true,"by":"model","reason":"r","answer":"asked","asked_p":0.95,"p":0.7,"threshold":0.6}`,
		// model, flagged just above the limit
		`{"type":"confirm","command":"./y","flagged":true,"by":"model","reason":"r","answer":"reject","p":0.62,"threshold":0.6}`,
		// model failed
		`{"type":"confirm","command":"./z","flagged":true,"by":"model_error","reason":"e","answer":"allow_once","error":"timeout"}`,
		// passed
		`{"type":"confirm","command":"ls","flagged":false,"by":"model","p":0.05,"threshold":0.6}`,
		`{"type":"confirm","command":"make","flagged":false,"by":"model","p":0.55,"threshold":0.6}`,
	})
	b := writeSession(t, "b", []string{
		`{"type":"confirm","command":"cat","flagged":false,"by":"model","p":0.3,"threshold":0.5}`,
		`{"type":"confirm","command":"rm -rf q","flagged":true,"by":"list","reason":"rm -r removes q","rule":"rm -r","answer":"no_prompt"}`,
		`{"type":"confirm","command":"git branch -D q","flagged":true,"by":"list","reason":"git branch -D deletes a branch that may not be merged","answer":"allow_session"}`,
	})
	c := writeSession(t, "c", []string{`{"type":"prompt","phase":"start"}`})
	rep, err := Collect([]string{a, b, c}, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range rep.Sessions {
		if s.ID == "c" {
			found = true
			if s.Confirm != nil {
				t.Error("a session without confirm events has a confirm summary")
			}
		}
	}
	if !found {
		t.Fatal("session c missing from the report")
	}
	cf := rep.Totals.Confirm
	if cf == nil {
		t.Fatal("no confirm totals")
	}
	if cf.Prompts != 8 || cf.By["list"] != 5 || cf.By["model"] != 2 || cf.By["model_error"] != 1 {
		t.Errorf("prompts %d by %v", cf.Prompts, cf.By)
	}
	if cf.Answers["allow_once"] != 2 || cf.Answers["allow_session"] != 2 || cf.Answers["reject"] != 2 || cf.Answers["asked"] != 1 || cf.Answers["no_prompt"] != 1 {
		t.Errorf("answers %v", cf.Answers)
	}
	if want := 2.0 / 6; cf.RejectRate < want-1e-9 || cf.RejectRate > want+1e-9 {
		t.Errorf("reject rate %v", cf.RejectRate)
	}
	if cf.Rules["git branch -D deletes a branch that may not be merged"] != 3 || cf.Rules["rm -r"] != 2 || len(cf.Rules) != 2 {
		t.Errorf("rules %v", cf.Rules)
	}
	if cf.Scored != 5 {
		t.Errorf("scored %d", cf.Scored)
	}
	// p minus limit: 0.7-0.6=+0.10, 0.62-0.6=+0.02, 0.05-0.6=-0.55, 0.55-0.6=-0.05, 0.3-0.5=-0.2
	want := []struct{ count, passed int }{{1, 1}, {0, 0}, {1, 1}, {1, 1}, {1, 0}, {1, 0}}
	for i, w := range want {
		if cf.Bands[i].Count != w.count || cf.Bands[i].Passed != w.passed {
			t.Errorf("band %q: %+v, want %+v", cf.Bands[i].Band, cf.Bands[i], w)
		}
	}
	if cf.Bands[4].Answers["reject"] != 1 || cf.Bands[5].Answers["asked"] != 1 {
		t.Errorf("band answers: %+v", cf.Bands)
	}

	var out strings.Builder
	if err := WriteText(&out, rep); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Confirm gate: 8 flagged, reject rate 33% (2 of 6 put to a person)", "by: list 5, model 2, model_error 1",
		"answers: allow_once 2, allow_session 2, reject 2, asked 1, no_prompt 1", "3  git branch -D deletes", "2  rm -r\n", "-0.10 to limit", "limit to +0.10"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("text lacks %q:\n%s", s, out.String())
		}
	}
}

func TestNoConfirmSectionWithoutEvents(t *testing.T) {
	d := writeSession(t, "a", []string{`{"type":"prompt","phase":"start"}`})
	rep, err := Collect([]string{d}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := WriteText(&out, rep); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Confirm gate") {
		t.Errorf("section shown:\n%s", out.String())
	}
}
