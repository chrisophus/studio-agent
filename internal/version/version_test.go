package version

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func set(t *testing.T, bi *debug.BuildInfo, ok bool) {
	old := ReadBuildInfo
	t.Cleanup(func() { ReadBuildInfo = old })
	ReadBuildInfo = func() (*debug.BuildInfo, bool) { return bi, ok }
}

func TestWithVCS(t *testing.T) {
	set(t, &debug.BuildInfo{GoVersion: "go1.99", Main: debug.Module{Version: "(devel)"}, Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: "0123456789abcdef0123"},
		{Key: "vcs.modified", Value: "true"},
		{Key: "vcs.time", Value: "2025-01-02T03:04:05Z"},
	}}, true)
	i := Get()
	want := "devel commit 0123456789ab modified time 2025-01-02T03:04:05Z go1.99"
	if i.String() != want {
		t.Errorf("got %q, want %q", i.String(), want)
	}
	if !strings.Contains(i.JSON(), `"commit":"0123456789ab"`) || !strings.Contains(i.JSON(), `"modified":true`) {
		t.Errorf("json %s", i.JSON())
	}
}

func TestTaggedClean(t *testing.T) {
	set(t, &debug.BuildInfo{GoVersion: "go1.99", Main: debug.Module{Version: "v1.2.3"}, Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: "abc"}, {Key: "vcs.modified", Value: "false"}, {Key: "vcs.time", Value: "t"},
	}}, true)
	if got, want := Get().String(), "v1.2.3 commit abc clean time t go1.99"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithoutVCS(t *testing.T) {
	set(t, &debug.BuildInfo{GoVersion: "go1.99"}, true)
	i := Get()
	if i.Commit != "" || i.Modified || i.Version != "devel" {
		t.Errorf("%+v", i)
	}
	if got, want := i.String(), "devel commit unknown time unknown go1.99"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	set(t, nil, false)
	if Get().Version != "devel" {
		t.Error("no build info")
	}
}

func TestCommand(t *testing.T) {
	set(t, &debug.BuildInfo{GoVersion: "go1.99", Main: debug.Module{Version: "v1.2.3"}}, true)
	for _, c := range []struct {
		args []string
		want string
		bad  bool
	}{
		{nil, "v1.2.3 commit unknown time unknown go1.99\n", false},
		{[]string{"-json"}, Get().JSON() + "\n", false},
		{[]string{"-h"}, "usage: prog version [-json]\n", false},
		{[]string{"extra"}, "", true},
		{[]string{"-nope"}, "", true},
	} {
		var out strings.Builder
		err := Command("prog", c.args, &out)
		if (err != nil) != c.bad || out.String() != c.want {
			t.Errorf("%v: %q, %v", c.args, out.String(), err)
		}
		if c.bad && err != nil && !strings.Contains(err.Error(), "usage: prog version [-json]") {
			t.Errorf("%v: the error names no usage: %v", c.args, err)
		}
	}
}

// Each program prints its own build and ends. The clients pass arguments they
// do not know to studio-agent, so without the command they would start.
func TestEveryProgramHasTheCommand(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"studio-agent", "studio-agent-tui", "studio-agent-web"} {
		bin := filepath.Join(dir, p)
		if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/"+p).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", p, err, out)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, bin, "version", "-json")
		// No studio-agent beside it or on PATH, and an empty home: it must need neither.
		home := t.TempDir()
		cmd.Env = []string{"HOME=" + home, "PATH=" + home}
		out, err := cmd.CombinedOutput()
		cancel()
		var i Info
		if err != nil || json.Unmarshal(out, &i) != nil || i.GoVersion != runtime.Version() {
			t.Errorf("%s version -json: %v\n%s", p, err, out)
		}
	}
}
