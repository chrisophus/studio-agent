// Package version says which build of the agent is running, from the build
// info Go embeds in the binary.
package version

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime/debug"
	"strings"
)

// ReadBuildInfo is where the build info comes from; a test sets it.
var ReadBuildInfo = debug.ReadBuildInfo

// Info is one build.
type Info struct {
	// Version is the module version of a tagged build, else "devel".
	Version string `json:"version"`
	// Commit is the first 12 characters of vcs.revision, empty when the
	// binary carries no vcs information.
	Commit   string `json:"commit"`
	Modified bool   `json:"modified"`
	// Time is the commit's time.
	Time      string `json:"time"`
	GoVersion string `json:"go_version"`
}

// Get reads the running build's information.
func Get() Info {
	i := Info{Version: "devel"}
	bi, ok := ReadBuildInfo()
	if !ok || bi == nil {
		return i
	}
	i.GoVersion = bi.GoVersion
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		i.Version = v
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			i.Commit = s.Value
			if len(i.Commit) > 12 {
				i.Commit = i.Commit[:12]
			}
		case "vcs.modified":
			i.Modified = s.Value == "true"
		case "vcs.time":
			i.Time = s.Value
		}
	}
	return i
}

// String is the one line `studio-agent version` prints.
func (i Info) String() string {
	commit, tree, when := i.Commit, "", i.Time
	if commit == "" {
		commit = "unknown"
	} else if i.Modified {
		tree = " modified"
	} else {
		tree = " clean"
	}
	if when == "" {
		when = "unknown"
	}
	return strings.TrimSpace(fmt.Sprintf("%s commit %s%s time %s %s", i.Version, commit, tree, when, i.GoVersion))
}

// Command is the `version [-json]` command of the program prog, with the
// arguments after "version"; each of the programs has it.
func Command(prog string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	usage := fmt.Sprintf("usage: %s version [-json]", prog)
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(out, usage)
		return err
	} else if err != nil {
		return fmt.Errorf("%w\n%s", err, usage)
	}
	if fs.NArg() > 0 {
		return errors.New(usage)
	}
	line := Get().String()
	if *asJSON {
		line = Get().JSON()
	}
	_, err := fmt.Fprintln(out, line)
	return err
}

// JSON is the same information as an object.
func (i Info) JSON() string {
	b, _ := json.Marshal(i)
	return string(b)
}
