package stats

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/llm"
)

func modelEvent(ctx int) string {
	return fmt.Sprintf(`{"type":"model","model":"claude-sonnet-5-5","usage":{"in":10,"cache_read":%d,"cache_write":200,"out":100}}`, ctx)
}

func TestReplayHandsLongPromptsToACheaperModel(t *testing.T) {
	events := []string{`{"type":"prompt","phase":"start"}`}
	for i := 0; i < 6; i++ {
		events = append(events, modelEvent(20000+i*3000))
	}
	events = append(events, `{"type":"prompt","phase":"start"}`, modelEvent(24000), modelEvent(24500))
	// A later call reads the smaller context, until the context drops.
	events = append(events, `{"type":"sub_start","session":"x","tier":"cheap"}`,
		`{"type":"sub_end","session":"x","stop":"end","cost":0.01,"saved_usd":0.04,"suggested":true}`,
		`{"type":"sub_start","session":"y","tier":"cheap"}`,
		`{"type":"sub_end","session":"y","stop":"error","cost":0.01}`)
	dir := writeSession(t, "s", events)

	rep, err := ReplayAutoSub([]string{dir}, DefaultReplay)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Prompts != 2 || rep.Calls != 8 || rep.HandedOff != 1 {
		t.Errorf("prompts %d, calls %d, handed off %d; want 2, 8, 1", rep.Prompts, rep.Calls, rep.HandedOff)
	}
	if rep.Baseline <= 0 || rep.With >= rep.Baseline || rep.Change > -0.3 {
		t.Errorf("baseline %.4f, with %.4f (%.0f%%): a Haiku sub on a 6-call prompt should cost far less", rep.Baseline, rep.With, rep.Change*100)
	}
	same := DefaultReplay
	same.SubModel = "claude-sonnet-5-5"
	same.Extra = 2
	if r, _ := ReplayAutoSub([]string{dir}, same); r.With <= rep.With {
		t.Errorf("a same-tier sub with twice the calls (%.4f) should cost more than Haiku (%.4f)", r.With, rep.With)
	}
	if rs := rep.Real; rs.Subs != 2 || rs.Failed != 1 || rs.Suggested != 1 || rs.RedoRate != 0.5 || rs.ByTier["cheap"] != 2 {
		t.Errorf("real subs %+v", rs)
	}
	var b strings.Builder
	if err := WriteReplay(&b, rep); err != nil || !strings.Contains(b.String(), "redo rate") {
		t.Errorf("report %q, err %v", b.String(), err)
	}
}

func TestReplayLeavesOutUnpricedModelsAndUnknownSubModel(t *testing.T) {
	dir := writeSession(t, "s", []string{`{"type":"prompt","phase":"start"}`, `{"type":"model","model":"mystery","usage":{"in":10}}`})
	rep, err := ReplayAutoSub([]string{dir}, DefaultReplay)
	if err != nil || rep.Skipped != 1 || rep.Baseline != 0 {
		t.Errorf("report %+v, err %v", rep, err)
	}
	o := DefaultReplay
	o.SubModel = "mystery"
	if _, err := ReplayAutoSub([]string{dir}, o); err == nil {
		t.Error("an unpriced sub model should be refused")
	}
}

// Two long prompts back to back, with no drop in context between them: the
// second is replaced by its sub in full, so what the first one removed from the
// context must not be taken off its calls again.
func TestReplayDoesNotSubtractTwiceAcrossBackToBackHandedOffPrompts(t *testing.T) {
	call := func(ctx int64) replayCall {
		return replayCall{usage: llm.Usage{In: 10, CacheRead: ctx, CacheWrite: 200, Out: 100}, model: "claude-sonnet-5-5"}
	}
	first := []replayCall{call(20000), call(23000), call(26000), call(29000)}
	second := []replayCall{call(30000), call(33000), call(36000), call(39000)}
	o := DefaultReplay
	o.MinCalls = 3
	price := llm.Model{Model: o.SubModel}.PriceOf()
	run := func(calls []replayCall, bounds [][2]int) (base, with float64) {
		var handed int
		base, with, ok := replaySession(calls, bounds, o, price, &handed)
		if !ok {
			t.Fatal("unpriced model")
		}
		return base, with
	}
	b1, w1 := run(first, [][2]int{{0, 4}})
	b2, w2 := run(second, [][2]int{{0, 4}})
	both := append(append([]replayCall{}, first...), second...)
	b, w := run(both, [][2]int{{0, 4}, {4, 8}})
	want := b + (w1 - b1) + (w2 - b2)
	if math.Abs(w-want) > 1e-9 {
		t.Errorf("with = %.6f, want %.6f: each handed-off prompt's saving counts once", w, want)
	}
}
