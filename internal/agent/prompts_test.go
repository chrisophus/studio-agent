package agent

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var promptTextCall = regexp.MustCompile(`promptText\("([^"]+)"\)`)

// TestPromptFilesAreLoadedAndNotEmpty: an empty file would send a model no
// instruction, and a file no code loads would be edited to no effect.
func TestPromptFilesAreLoadedAndNotEmpty(t *testing.T) {
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	loaded := map[string]bool{}
	for _, f := range sources {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range promptTextCall.FindAllStringSubmatch(string(src), -1) {
			loaded[m[1]] = true
		}
	}
	files := 0
	err = filepath.WalkDir("prompts", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		name, isMD := strings.CutSuffix(strings.TrimPrefix(filepath.ToSlash(path), "prompts/"), ".md")
		if !isMD || !loaded[name] {
			t.Errorf("no code loads %s", path)
			return nil
		}
		if promptText(name) == "" {
			t.Errorf("%s is empty", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 || files != len(loaded) {
		t.Errorf("%d prompt files, and the code loads %d", files, len(loaded))
	}
}

// TestPromptsFillTheirPlaces: fmt marks a place with no value, a value with no
// place and a stray percent sign with "%!". go vet cannot see that in a file.
func TestPromptsFillTheirPlaces(t *testing.T) {
	for name, p := range map[string]string{
		"task":        systemPrompt(ModeTask, "t.json", "img", "studio-agent", nil, false, false, nil),
		"interactive": systemPrompt(ModeInteractive, "t.json", "img", "studio-agent", nil, false, false, nil),
		"previous":    fmt.Sprintf(previousPrompt, PreviousEnv),
		"side-cached": fmt.Sprintf(sideAsk, "where"),
	} {
		if strings.Contains(p, "%!") || strings.Contains(p, "%[") {
			t.Errorf("%s has a place that is not filled:\n%s", name, p)
		}
	}
}
