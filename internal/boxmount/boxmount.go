// Package boxmount places the mounts of a sandboxed command's box where no
// other command can redirect them.
//
// bwrap mounts by path, also when it is given an open fd: it turns the fd back
// into a path and compares inodes only after the mount. A command of another
// session that can rename a directory on that path can swap it for a link and
// back in between. So the paths commands can write are not given to bwrap.
// This package's helper, the agent's own binary started again in a user and
// mount namespace of its own, opens each one without following a link, builds
// their mount tree by fd below a private tmpfs, and then becomes bwrap, which
// binds only from there.
package boxmount

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// marker is the first argument that makes the binary act as the helper.
const marker = "studio-agent-box-mounts"

// Op is one mount, in order; a later one may lie inside an earlier one.
type Op struct {
	// Kind is "bind", "tmpfs", or "ro", which makes the tmpfs made at Dest by
	// an earlier Op read-only.
	Kind string
	Src  string `json:",omitempty"`
	Dest string
	RO   bool `json:",omitempty"`
	// Try leaves the bind out when Src is gone or has a link in it.
	Try bool `json:",omitempty"`
}

type plan struct {
	Bwrap string
	// Before and After are bwrap's arguments around the binds of Ops.
	Before, After []string
	Ops           []Op
	// UID and GID are the agent's, which the helper maps to themselves.
	UID, GID int
}

// Argv is the command line that starts a box; the command is appended to it.
// The command must be prepared with Attach.
func Argv(before []string, ops []Op, after []string) []string {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		bwrap = "bwrap"
	}
	b, _ := json.Marshal(plan{Bwrap: bwrap, Before: before, After: after, Ops: ops, UID: os.Getuid(), GID: os.Getgid()})
	return []string{"/proc/self/exe", marker, string(b)}
}

// tops are the destinations that lie inside no other: the ones bwrap binds,
// each with all that is mounted below it.
func tops(ops []Op) []string {
	var out []string
	seen := map[string]bool{}
	for _, o := range ops {
		inside := seen[o.Dest]
		for _, p := range ops {
			inside = inside || p.Dest != o.Dest && strings.HasPrefix(o.Dest, strings.TrimSuffix(p.Dest, "/")+"/")
		}
		if !inside {
			seen[o.Dest] = true
			out = append(out, o.Dest)
		}
	}
	return out
}

func clean(p string) string { return filepath.Clean("/" + p) }
