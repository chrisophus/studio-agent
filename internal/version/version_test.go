package version

import (
	"runtime/debug"
	"strings"
	"testing"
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
