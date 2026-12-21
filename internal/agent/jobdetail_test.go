package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A client can list jobs with the end of their output, and the user can stop
// one: the model hears of it with the next prompt, without a turn of its own.
func TestJobDetailsAndUserStop(t *testing.T) {
	s := jobSession(t, nil)
	res := s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "echo first; echo second; exec sleep 60"})
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	var d []JobDetail
	for i := 0; i < 100; i++ {
		d = s.JobDetails(true)
		if len(d) == 1 && strings.Contains(d[0].Output, "second") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(d) != 1 || d[0].State != "running" || d[0].Output != "first\nsecond" || d[0].ID != 1 || d[0].Log == "" {
		t.Fatalf("details: %+v", d)
	}
	if got := s.JobDetails(false); got[0].Output != "" {
		t.Errorf("output without asking: %q", got[0].Output)
	}
	if err := s.StopJobByUser(1); err != nil {
		t.Fatal(err)
	}
	d = s.JobDetails(false)
	if d[0].State != "stopped" || d[0].Seconds <= 0 || d[0].Seconds > 30 {
		t.Errorf("after stop: %+v", d[0])
	}
	if s.HasJobNotices() {
		t.Error("a user's stop would wake the agent")
	}
	if note := s.jobNote(); !strings.Contains(note, "stopped by the user") {
		t.Errorf("the next prompt's note: %q", note)
	}
	if err := s.StopJobByUser(1); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("second stop: %v", err)
	}
	if err := s.StopJobByUser(9); err == nil {
		t.Error("stopping a job that does not exist")
	}
}
