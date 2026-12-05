package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
)

func TestHideMemorySetting(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent.json")
	t.Setenv("STUDIO_AGENT_CONFIG", absent)
	t.Setenv("STUDIO_AGENT_HIDE_MEMORY", "0")
	protectMemory()
	if !dumpable() {
		t.Fatal("with hide_memory off the process must stay dumpable")
	}
	t.Setenv("STUDIO_AGENT_HIDE_MEMORY", "")
	cfg := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(cfg, []byte(`{"hide_memory": false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfg)
	protectMemory()
	if !dumpable() {
		t.Fatal("the config file's hide_memory=false must keep the process dumpable")
	}
	if hide, _ := config.HidesMemory(); hide {
		t.Error("config false ignored")
	}
	t.Setenv("STUDIO_AGENT_HIDE_MEMORY", "1")
	if hide, _ := config.HidesMemory(); !hide {
		t.Error("the variable should win over the file")
	}
}
