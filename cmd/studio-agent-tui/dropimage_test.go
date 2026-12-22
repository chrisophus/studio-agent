package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func writePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), uint8(x ^ y), 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A file dragged into the terminal arrives as its path, written as the
// terminal likes: quoted, with escaped spaces, bare, or as a file URL.
// macOS names screenshots with a narrow no-break space before AM/PM, which
// a path typed by hand has as a plain space.
func TestDroppedImagePathsAreFound(t *testing.T) {
	dir := t.TempDir()
	shot := filepath.Join(dir, "Screenshot 2026-12-22 at 3.05.29\u202fPM.png")
	plain := filepath.Join(dir, "a b.jpg")
	bare := filepath.Join(dir, "bare.png")
	txt := filepath.Join(dir, "notes.txt")
	for _, p := range []string{shot, plain, bare, txt} {
		writePNG(t, p, 4, 4)
	}
	typed := strings.ReplaceAll(shot, "\u202f", " ")
	for _, c := range []struct {
		name, text string
		want       []string
	}{
		{"single quoted, two", "like this: '" + shot + "' '" + plain + "'", []string{shot, plain}},
		{"double quoted", `see "` + plain + `" please`, []string{plain}},
		{"escaped spaces", "look " + strings.ReplaceAll(plain, " ", `\ `) + " here", []string{plain}},
		{"bare", "look at " + bare + ", thanks", []string{bare}},
		{"file url", "file://" + strings.ReplaceAll(plain, " ", "%20"), []string{plain}},
		{"typed screenshot name", "'" + typed + "'", []string{shot}},
		{"not an image", "'" + txt + "'", nil},
		{"missing", "'" + filepath.Join(dir, "gone.png") + "'", nil},
		{"same twice", bare + " and " + bare, []string{bare}},
	} {
		if got := droppedImages(c.text); !slices.Equal(got, c.want) {
			t.Errorf("%s: droppedImages(%q) = %q, want %q", c.name, c.text, got, c.want)
		}
	}
}

// A big screenshot is scaled to fit what the model takes; a small one is
// sent as it is.
func TestLoadImageScalesBigOnesDown(t *testing.T) {
	dir := t.TempDir()
	big, small := filepath.Join(dir, "big.png"), filepath.Join(dir, "small.png")
	writePNG(t, big, 3000, 1000)
	writePNG(t, small, 40, 30)
	for _, c := range []struct {
		path string
		w, h int
	}{{big, maxImageSide, maxImageSide / 3}, {small, 40, 30}} {
		mime, data, err := loadImage(c.path)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := base64.StdEncoding.DecodeString(data)
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if mime != "image/"+format || cfg.Width != c.w || cfg.Height != c.h {
			t.Errorf("%s: %s %dx%d (%s), want %dx%d", filepath.Base(c.path), mime, cfg.Width, cfg.Height, format, c.w, c.h)
		}
	}
}

// Sending a message with a dropped image sends the image with it, and the
// conversation says it was attached.
func TestSendAttachesADroppedImage(t *testing.T) {
	f := &fakeAgent{}
	m := newModel(f, options{cwd: "/work"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.connect()())
	shot := filepath.Join(t.TempDir(), "shot.png")
	writePNG(t, shot, 20, 10)
	cmd := typeLine(m, "what is this? '"+shot+"'")
	updateWith(m, cmd)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.prompts) != 1 {
		t.Fatalf("%d prompts", len(f.prompts))
	}
	var images, texts int
	for _, b := range f.prompts[0].Prompt {
		if b.Image != nil && b.Image.MimeType == "image/png" && b.Image.Data != "" {
			images++
		}
		if b.Text != nil && strings.Contains(b.Text.Text, shot) {
			texts++
		}
	}
	if images != 1 || texts != 1 {
		t.Errorf("prompt has %d images and %d texts with the path: %+v", images, texts, f.prompts[0].Prompt)
	}
	if v := m.vp.View(); !strings.Contains(v, "image attached: shot.png") {
		t.Errorf("no attachment note in:\n%s", v)
	}
}
