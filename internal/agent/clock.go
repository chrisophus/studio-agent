package agent

import (
	"fmt"
	"math"
	"time"
)

// clock is what a prompt knows about the limit its driver may cut it at. The
// agent never cuts the turn itself: it only tells the model how much is left.
// The zero value means no limit is known.
type clock struct {
	start    time.Time
	deadline time.Time
	// noted is set once the note about the time left has been shown.
	noted bool
}

func (c *clock) known() bool { return !c.deadline.IsZero() }

func (c *clock) left(now time.Time) time.Duration { return max(c.deadline.Sub(now), 0) }

// minutesLeft is the time left in whole minutes, rounded up, so "0 min left"
// means the limit has been reached.
func minutesLeft(d time.Duration) int { return int(math.Ceil(d.Minutes())) }

// field is the footer's addition: " | N min left", or "" without a limit.
func (c *clock) field(now time.Time) string {
	if !c.known() {
		return ""
	}
	return fmt.Sprintf(" | %d min left", minutesLeft(c.left(now)))
}

// noteAfter is how low the time left must be before the note is shown: 20% of
// the limit or 3 minutes, whichever is more.
func (c *clock) noteAfter() time.Duration {
	return max(c.deadline.Sub(c.start)/5, 3*time.Minute)
}

// note returns the line to show once when the time left has run low, and "" at
// every other call.
func (c *clock) note(now time.Time) string {
	if !c.known() || c.noted || c.left(now) > c.noteAfter() {
		return ""
	}
	c.noted = true
	n := minutesLeft(c.left(now))
	if n == 0 {
		return "[harness] the time limit for this turn has been reached: stop starting new work, leave the work in a state the next turn can continue from, and say where you are.\n"
	}
	unit := "minutes"
	if n == 1 {
		unit = "minute"
	}
	return fmt.Sprintf("[harness] about %d %s left in this turn: leave the work in a state the next turn can continue from, and say where you are.\n", n, unit)
}

// usage is the line added to the result of a command whose timeout reaches
// past the deadline, or "" when it does not.
func (c *clock) usage(began time.Time, timeoutS int, now time.Time) string {
	// Report the timeout runBash applies, not the one asked for; the clamp also
	// keeps the Duration below from overflowing.
	timeoutS = min(max(timeoutS, 1), MaxTimeoutS)
	if !c.known() || !began.Add(time.Duration(timeoutS)*time.Second).After(c.deadline) {
		return ""
	}
	return fmt.Sprintf("\n[harness] timeout_s %d reached past this turn's time limit. The command took %.1f min; the turn has used %.1f of %.1f min.",
		timeoutS, now.Sub(began).Minutes(), now.Sub(c.start).Minutes(), c.deadline.Sub(c.start).Minutes())
}
