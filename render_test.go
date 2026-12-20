package main

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderCardFitsTheCard(t *testing.T) {
	out := filepath.Join(t.TempDir(), "card.png")
	if err := runRender([]string{"card", "-o", out}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	// Two points and a row of chips: far shorter than the default 26-row pane.
	if b := img.Bounds(); b.Dy() >= b.Dx()/2 {
		t.Fatalf("card is %dx%d, want it sized to the card", b.Dx(), b.Dy())
	}
}

func TestRenderCardUnknownSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	err := runRender([]string{"card", "-session", "nope", "-o", filepath.Join(t.TempDir(), "c.png")})
	if err == nil || !strings.Contains(err.Error(), "no card") {
		t.Fatalf("err = %v, want no card", err)
	}
}
