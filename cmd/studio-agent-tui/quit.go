package main

import (
	"time"
)

// Waits at quit. The agent's note that this client left may trail the end of
// the connection a little; a child that does not end is killed after killAfter.
const (
	leftWait  = 5 * time.Second
	leftGrace = 500 * time.Millisecond
	killAfter = 5 * time.Second
)

// awaitLeft waits for the agent's note that this client left (left closed,
// note set) or for the end of the connection (done), after which a note still
// on its way is waited for up to grace. settled is false when neither came
// within limit: nothing is known about whether the agent is still shared.
func awaitLeft(left <-chan struct{}, note func() leftNote, done <-chan struct{}, grace, limit time.Duration) (still leftNote, settled bool) {
	take := func() {
		if n := note(); !n.stopped {
			still = n
		}
	}
	select {
	case <-left:
		take()
		return still, true
	case <-done:
		select {
		case <-left:
			take()
		case <-time.After(grace):
		}
		return still, true
	case <-time.After(limit):
		return leftNote{}, false
	}
}

// childFate is what becomes of the child at quit.
type childFate int

const (
	childRelease childFate = iota // it goes on: an agent for other clients, or nothing is known
	childWait                     // it ends: wait for it, kill it if it hangs
)

// fateOfChild decides it. kept is the pid of an agent asked to keep running (0
// if none), still what the agent said, settled whether it said anything or the
// connection ended. Only an agent serving other clients is released; a child
// that is the agent but was stopped, or only the adapter of another agent, is
// waited for. When nothing is known the child is released, never killed.
func fateOfChild(kept int, still leftNote, settled bool, childPid int) childFate {
	if (kept != 0 || still.pid != 0) && max(kept, still.pid) == childPid {
		return childRelease
	}
	if !settled {
		return childRelease
	}
	return childWait
}
