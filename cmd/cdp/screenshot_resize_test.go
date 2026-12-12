package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestDownsizeImage(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}

	// Already within maxWidth: returned unchanged.
	same, err := downsizeImage(raw.Bytes(), 300, "image/png")
	if err != nil {
		t.Fatalf("downsizeImage no-op: %v", err)
	}
	if !bytes.Equal(same, raw.Bytes()) {
		t.Error("expected image within maxWidth to be returned unchanged")
	}

	// Downscale 200x100 -> 50x25.
	scaled, err := downsizeImage(raw.Bytes(), 50, "image/png")
	if err != nil {
		t.Fatalf("downsizeImage scale: %v", err)
	}
	got, _, err := image.Decode(bytes.NewReader(scaled))
	if err != nil {
		t.Fatalf("decode scaled: %v", err)
	}
	if got.Bounds().Dx() != 50 || got.Bounds().Dy() != 25 {
		t.Errorf("scaled bounds = %dx%d, want 50x25", got.Bounds().Dx(), got.Bounds().Dy())
	}
	r, g, b, _ := got.At(25, 12).RGBA()
	if r>>8 != 40 || g>>8 != 120 || b>>8 != 200 {
		t.Errorf("scaled pixel = (%d,%d,%d), want (40,120,200)", r>>8, g>>8, b>>8)
	}
}
