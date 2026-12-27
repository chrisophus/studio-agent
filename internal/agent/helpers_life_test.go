package agent

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// A helper started in one turn must still reach the session after that turn
// ends; closing the session is what ends the socket, and the caller is told so.
func TestHelperSocketOutlivesTheTurn(t *testing.T) {
	s := newSession(t, fakellm.New(t, fakellm.Step{Text: "ok"}))
	if _, err := s.Prompt(context.Background(), "hi", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if s.socket == "" {
		t.Fatal("the socket should still be served after the turn")
	}
	res, err := CallHelper(context.Background(), s.socket, HelperRequest{Kind: "about"})
	if err != nil || res.Error != "" {
		t.Fatalf("call after the turn: %v %q", err, res.Error)
	}
	var kinds []string
	for _, e := range readEvents(t, s) {
		if e.Type == "helper_end" {
			kinds = append(kinds, e.Type)
		}
	}
	if len(kinds) != 1 {
		t.Errorf("want one helper_end event, got %d", len(kinds))
	}
	sock := s.socket
	s.Close()
	_, err = CallHelper(context.Background(), sock, HelperRequest{Kind: "about"})
	if err == nil || !strings.Contains(err.Error(), "reaching the agent") {
		t.Errorf("after Close: %v", err)
	}
}

// At a prompt's end the session waits for a helper request whose caller hung
// up (a command of the turn, killed) to wind down, so nothing writes to the
// session after the prompt returns; a caller still there is not waited for.
func TestSettleHelpersWaitsOnlyForHungUpCallers(t *testing.T) {
	s := &Session{}
	gone := s.trackHelper()
	close(gone.hungUp)
	go func() { time.Sleep(200 * time.Millisecond); s.untrackHelper(gone) }()
	live := s.trackHelper()
	start := time.Now()
	s.settleHelpers()
	select {
	case <-gone.done:
	default:
		t.Error("returned before the hung-up request ended")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("waited %s for a caller still there", d)
	}
	s.untrackHelper(live)
}

// Stopping the session closes each helper's connection, which the reader also
// sees as a hang-up: the reason logged is the stop.
func TestHelperEndReasonPutsTheSessionStopFirst(t *testing.T) {
	live, stop := context.WithCancel(context.Background())
	defer stop()
	open, closed := make(chan struct{}), make(chan struct{})
	close(closed)
	if got := helperEndReason(live, open); got != "answered" {
		t.Errorf("answered: %q", got)
	}
	if got := helperEndReason(live, closed); got != "caller hung up" {
		t.Errorf("hung up: %q", got)
	}
	stop()
	if got := helperEndReason(live, closed); got != "session stopped serving helpers" {
		t.Errorf("session closed, connection closed with it: %q", got)
	}
}

// macOS's own temporary directory is long (56 bytes once /var is resolved to
// /private/var). The fallback socket still fits there, one for each session.
func TestFallbackHelperSocketFitsInALongTempDir(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base = evalOr(base)
	tmp := filepath.Join(base, strings.Repeat("t", 56-len(base)-1))
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	home := filepath.Join(base, strings.Repeat("h", 90))
	t.Setenv("STUDIO_AGENT_HOME", home)
	seen := map[string]bool{}
	for _, id := range []string{"20261227-153127-051408d396e64dcf", "20261227-153127-051408d396e64dd0"} {
		s := &Session{Dir: filepath.Join(home, "sessions", id), cfg: &config.Config{}}
		if err := os.MkdirAll(s.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		stop, err := s.serveHelpers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		if filepath.Dir(s.socket) != evalOr(FallbackHelpersDir()) || seen[s.socket] {
			t.Errorf("socket %s: want one of its own in %s", s.socket, FallbackHelpersDir())
		}
		seen[s.socket] = true
		conn, err := net.Dial("unix", s.socket)
		if err != nil {
			t.Errorf("the socket is not served: %v", err)
			continue
		}
		conn.Close()
	}
}
