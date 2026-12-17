package web

import (
	"encoding/json"
	"image/png"
	"io/fs"
	"strings"
	"testing"
)

// Every file the manifest and index.html point at must be embedded, or the
// server cannot serve it and the app is not installable.
func TestEmbeddedIconsMatchManifest(t *testing.T) {
	raw, err := fs.ReadFile(FS, "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Icons []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Icons) == 0 {
		t.Fatal("manifest lists no icons")
	}
	for _, ic := range m.Icons {
		if _, err := fs.Stat(FS, strings.TrimPrefix(ic.Src, "/")); err != nil {
			t.Errorf("icon %s is not embedded: %v", ic.Src, err)
		}
	}
	if _, err := fs.Stat(FS, "icons/apple-touch-icon.png"); err != nil {
		t.Errorf("apple touch icon is not embedded: %v", err)
	}
}

// A maskable icon is cropped by the OS: it must be full bleed and keep its
// artwork (pixels differing from the background) inside the central circle
// of 80% diameter, the W3C safe zone.
func TestMaskableIconIsFullBleedWithSafeZone(t *testing.T) {
	f, err := FS.Open("icons/icon-maskable-512.png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	if b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("size = %dx%d, want 512x512", b.Dx(), b.Dy())
	}
	bgR, bgG, bgB, a := img.At(0, 0).RGBA()
	if a != 0xffff {
		t.Fatal("corner pixel is not opaque: icon is not full bleed")
	}
	c, r := 256.0, 0.4*512
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			pr, pg, pb, _ := img.At(x, y).RGBA()
			if near(pr, bgR) && near(pg, bgG) && near(pb, bgB) {
				continue // background, allowing 8-bit antialiasing rounding
			}
			dx, dy := float64(x)+0.5-c, float64(y)+0.5-c
			if dx*dx+dy*dy > r*r {
				t.Fatalf("artwork pixel (%d,%d) lies outside the safe zone", x, y)
			}
		}
	}
}

// near reports whether two 16-bit channel values differ by at most 2/255.
func near(a, b uint32) bool {
	d := int(a) - int(b)
	if d < 0 {
		d = -d
	}
	return d <= 2*257
}
