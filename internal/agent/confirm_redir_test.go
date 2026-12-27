package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// redirCases lists every syntax.RedirOperator the parser defines, with what
// the confirm gate must do for it. A new operator in the parser (or an
// unhandled one) fails TestRedirOperatorTable until it is added here and, if
// it writes a file, to redirWritesFile.
var redirCases = []struct {
	op        syntax.RedirOperator
	form      string // the operator as written, before the file name
	bash      bool   // the bash parser can produce it
	flagged   bool   // flagStmt flags it onto an existing file outside cwd
	creates   bool   // the facts walk records the file it makes
	excluded  string // why it is neither flagged nor recorded
	wantWrite bool   // redirWritesFile reports a file written
}{
	{op: syntax.RdrOut, form: ">", bash: true, flagged: true, creates: true, wantWrite: true},
	{op: syntax.AppOut, form: ">>", bash: true, creates: true, wantWrite: true, excluded: "appends, keeps the old content"},
	{op: syntax.RdrIn, form: "<", bash: true, excluded: "reads"},
	{op: syntax.RdrInOut, form: "<>", bash: true, excluded: "opens read-write without truncating; not modelled as a write"},
	{op: syntax.DplIn, form: "<&", bash: true, excluded: "duplicates an input descriptor"},
	{op: syntax.DplOut, form: ">&", bash: true, flagged: true, creates: true, wantWrite: true},
	{op: syntax.RdrClob, form: ">|", bash: true, flagged: true, creates: true, wantWrite: true},
	{op: syntax.AppClob, form: ">>|", excluded: "zsh only"},
	{op: syntax.Hdoc, form: "<<", bash: true, excluded: "here-document, no file"},
	{op: syntax.DashHdoc, form: "<<-", bash: true, excluded: "here-document, no file"},
	{op: syntax.WordHdoc, form: "<<<", bash: true, excluded: "here-string, no file"},
	{op: syntax.RdrAll, form: "&>", bash: true, flagged: true, creates: true, wantWrite: true},
	{op: syntax.RdrAllClob, form: "&>|", excluded: "zsh only"},
	{op: syntax.AppAll, form: "&>>", bash: true, creates: true, wantWrite: true, excluded: "appends, keeps the old content"},
	{op: syntax.AppAllClob, form: "&>>|", excluded: "zsh only"},
}

func TestRedirOperatorTable(t *testing.T) {
	// Every operator the parser defines is in the table.
	seen := map[syntax.RedirOperator]bool{}
	for _, c := range redirCases {
		seen[c.op] = true
	}
	// The redirect operators are a contiguous run of tokens that ends just
	// before the process-substitution ones. If the parser adds an operator
	// there, CmdIn moves and the loop below covers it; if that stops being
	// true, this fails rather than letting the bound go stale.
	last := syntax.RedirOperator(syntax.CmdIn) - 1
	if last < syntax.AppAllClob {
		t.Fatalf("RedirOperator range shrank: last %s", last)
	}
	for op := syntax.RdrOut; op <= last; op++ {
		if !seen[op] {
			t.Errorf("redirect operator %s is not in redirCases: decide whether it writes a file", op)
		}
	}

	tmpRoot := t.TempDir()
	outside := filepath.Join(nonTempDir(t), "out.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range redirCases {
		t.Run(c.form, func(t *testing.T) {
			if c.excluded == "" && !(c.flagged && c.creates) {
				t.Fatal("a case that is not excluded must say it is flagged and created")
			}
			// Not t.TempDir: a subtest name with "&" or ">" would be in the path.
			cwd, err := os.MkdirTemp(tmpRoot, "case-")
			if err != nil {
				t.Fatal(err)
			}
			command := "echo hi " + c.form + " " + outside
			f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
			if !c.bash {
				if err == nil {
					t.Fatalf("bash now parses %s: update the table", c.form)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse %q: %v", command, err)
			}
			var r *syntax.Redirect
			syntax.Walk(f, func(n syntax.Node) bool {
				if x, ok := n.(*syntax.Redirect); ok {
					r = x
				}
				return true
			})
			if r == nil || r.Op != c.op {
				t.Fatalf("%q did not parse to operator %s", command, c.op)
			}
			if writes, _ := redirWritesFile(r); writes != c.wantWrite {
				t.Errorf("redirWritesFile = %v, want %v", writes, c.wantWrite)
			}
			if got := flagWithin(t, command, cwd) != ""; got != c.flagged {
				t.Errorf("flagged onto an existing file outside cwd = %v, want %v", got, c.flagged)
			}
			// The facts walk records a file only if it does not exist yet.
			target := filepath.Join(cwd, "new.txt")
			made, _ := commandMakes("echo hi "+c.form+" "+target, cwd)
			if got := len(made) == 1 && made[0] == target; got != c.creates {
				t.Errorf("facts walk records the created file = %v, want %v (made %v)", got, c.creates, made)
			}
		})
	}
}

// TestRedirFlagMatchesBash runs each redirect form in a real bash against an
// existing file and checks that the forms which replace it are the forms the
// gate flags.
func TestRedirFlagMatchesBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("this test compares against real bash, which is not on PATH: %v", err)
	}
	outside := filepath.Join(nonTempDir(t), "out.txt")
	cwd := t.TempDir()
	for _, form := range []string{">", ">|", "&>", ">&", "1>&", ">>", "&>>"} {
		t.Run(form, func(t *testing.T) {
			if err := os.WriteFile(outside, []byte("old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bash, "-c", "echo new "+form+" "+outside)
			cmd.Dir = cwd
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("bash: %v: %s", err, out)
			}
			b, err := os.ReadFile(outside)
			if err != nil {
				t.Fatal(err)
			}
			replaced := !strings.Contains(string(b), "old")
			// Restore the file: the gate looks at an existing one.
			if err := os.WriteFile(outside, []byte("old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			flagged := flagWithin(t, "echo new "+form+" "+outside, cwd) != ""
			if flagged != replaced {
				t.Errorf("bash replaces the file = %v, the gate flags it = %v", replaced, flagged)
			}
		})
	}
}
