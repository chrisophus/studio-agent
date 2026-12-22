package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// A file dragged into the terminal arrives as text: its path, which the
// terminal quotes ('...' or "..."), escapes (a\ b), leaves bare, or writes
// as a file:// URL. An image so dropped is sent with the message, so the
// model sees it, not just its name.

// maxImageSide and maxImageBytes are what an image may be before it is
// scaled down: the model takes images up to about 1568 pixels a side and 5
// MB, and larger ones only cost more.
const (
	maxImageSide  = 1568
	maxImageBytes = 3_750_000
)

var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp",
}

// pathRE finds the candidates: quoted strings, file URLs, and paths that
// start at / or ~/ and run to an unescaped space.
var pathRE = regexp.MustCompile(`'([^']+)'|"([^"]+)"|(file://\S+)|((?:~/|/)(?:\\.|[^\s'"\\])+)`)

// droppedImages is the image files that text names, each once, in order.
func droppedImages(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range pathRE.FindAllStringSubmatch(text, -1) {
		var p string
		switch {
		case m[1] != "":
			p = m[1]
		case m[2] != "":
			p = m[2]
		case m[3] != "":
			u, err := url.Parse(m[3])
			if err != nil {
				continue
			}
			p = u.Path
		default:
			p = strings.TrimRight(unescapePath(m[4]), ".,;:!?)")
		}
		p = expandHome(p)
		if imageTypes[strings.ToLower(filepath.Ext(p))] == "" {
			continue
		}
		if real := existing(p); real != "" && !seen[real] {
			seen[real] = true
			out = append(out, real)
		}
	}
	return out
}

func unescapePath(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// existing is p if it is a file; failing that, p with the narrow no-break
// space macOS puts before AM or PM in screenshot names, which a path typed
// or copied by hand has as a plain space.
func existing(p string) string {
	if !filepath.IsAbs(p) {
		return ""
	}
	for _, c := range []string{p, strings.NewReplacer(" AM.", "\u202fAM.", " PM.", "\u202fPM.").Replace(p)} {
		if st, err := os.Stat(c); err == nil && st.Mode().IsRegular() {
			return c
		}
	}
	return ""
}

// loadImage reads an image to send: as it is when it is small enough,
// otherwise scaled to fit maxImageSide and written as PNG, or JPEG when the
// PNG is still too big.
func loadImage(path string) (mime, data string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	mime = imageTypes[strings.ToLower(filepath.Ext(path))]
	cfg, _, cerr := image.DecodeConfig(bytes.NewReader(raw))
	if cerr == nil && len(raw) <= maxImageBytes && max(cfg.Width, cfg.Height) <= maxImageSide {
		return mime, base64.StdEncoding.EncodeToString(raw), nil
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if s := max(w, h); s > maxImageSide {
		w, h = max(1, w*maxImageSide/s), max(1, h*maxImageSide/s)
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return "", "", err
	}
	mime = "image/png"
	if out.Len() > maxImageBytes {
		out.Reset()
		if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 85}); err != nil {
			return "", "", err
		}
		mime = "image/jpeg"
	}
	return mime, base64.StdEncoding.EncodeToString(out.Bytes()), nil
}
