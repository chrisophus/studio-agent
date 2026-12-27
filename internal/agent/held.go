package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/chrisophus/studio-agent/internal/config"
)

// HolderFile is the file in a session's directory that names the agent
// process holding the session while that agent can be attached to.
const HolderFile = "agent.json"

// Holder is a running agent that holds a session and listens on a Unix
// socket for a client to attach.
type Holder struct {
	PID    int    `json:"pid"`
	Socket string `json:"socket"`
}

// WriteHolder records h as the holder of the session in dir.
func WriteHolder(dir string, h Holder) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return writeFileIn(dir, HolderFile, append(b, '\n'))
}

// RemoveHolder removes the session's holder file if it names pid.
func RemoveHolder(dir string, pid int) {
	if h, ok := readHolder(dir); ok && h.PID == pid {
		_ = os.Remove(filepath.Join(dir, HolderFile))
	}
}

// ReadHolder returns the live agent that holds the session in dir. A holder
// file whose process is gone, or whose socket is no longer there, is stale:
// it is removed and ok is false. The socket is not dialed: a connection is an
// attach, and takes the agent from its current client.
func ReadHolder(dir string) (h Holder, ok bool) {
	h, ok = readHolder(dir)
	if !ok {
		return Holder{}, false
	}
	// The file lies in a directory a boxed command can write, so the socket
	// it names is trusted only where the agent puts it.
	if filepath.Clean(h.Socket) != filepath.Join(AgentsDir(), fmt.Sprintf("%d.sock", h.PID)) {
		_ = os.Remove(filepath.Join(dir, HolderFile))
		return Holder{}, false
	}
	if !alive(h.PID) {
		_ = os.Remove(filepath.Join(dir, HolderFile))
		return Holder{}, false
	}
	if fi, err := os.Stat(h.Socket); err != nil || fi.Mode()&os.ModeSocket == 0 {
		_ = os.Remove(filepath.Join(dir, HolderFile))
		return Holder{}, false
	}
	return h, true
}

func readHolder(dir string) (Holder, bool) {
	b, err := os.ReadFile(filepath.Join(dir, HolderFile))
	if err != nil {
		return Holder{}, false
	}
	var h Holder
	if json.Unmarshal(b, &h) != nil || h.PID <= 0 || h.Socket == "" {
		return Holder{}, false
	}
	return h, true
}

// alive says whether a process with this pid exists.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// SharedSocket is where the agent with this pid listens for clients that
// share it (see internal/share).
func SharedSocket(pid int) string {
	return filepath.Join(AgentsDir(), fmt.Sprintf("%d.share.sock", pid))
}

// AgentsDir holds the sockets and logs of the agents kept running after
// their client left.
func AgentsDir() string {
	return filepath.Join(Home(), "agents")
}

// HeldError says another running agent holds the session, so opening it to
// write would lose a turn: the holder keeps the transcript in memory and its
// next save replaces what was written.
type HeldError struct {
	ID  string // the session's id, the name of its directory
	PID int
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("session %s is held by an agent still running (pid %d); attach to it: studio-agent attach %s", e.ID, e.PID, e.ID)
}

// LoadForWrite is Load for a caller that will write to the session. It refuses
// with a *HeldError when a live agent other than this process holds it.
func LoadForWrite(cfg *config.Config, dir string) (*Session, error) {
	if h, ok := ReadHolder(dir); ok && h.PID != os.Getpid() {
		return nil, &HeldError{ID: filepath.Base(filepath.Clean(dir)), PID: h.PID}
	}
	return Load(cfg, dir)
}
