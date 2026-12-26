package main

import (
	"image"
	"image/color"
	"testing"
)

func TestLookOf(t *testing.T) {
	card := func(kinds ...string) *Card {
		c := &Card{}
		for _, k := range kinds {
			c.Points = append(c.Points, CardPoint{Kind: k, Text: k})
		}
		return c
	}
	for _, c := range []struct {
		name string
		a    Agent
		want stateLook
	}{
		{"asking", Agent{State: stWaiting}, lookBlocked},
		{"working", Agent{State: stWorking}, lookWorking},
		{"finished", Agent{State: stIdle}, lookDone},
		{"finished, card without points", Agent{State: stIdle, Card: card()}, lookDone},
		{"finished with an error", Agent{State: stIdle, Card: card("done", "error")}, lookTrouble},
		{"working again after an error", Agent{State: stWorking, Card: card("error")}, lookWorking},
		{"ended", Agent{State: stEnded}, lookIdle},
	} {
		if got := lookOf(c.a); got != c.want {
			t.Errorf("%s: look %d, want %d", c.name, got, c.want)
		}
	}
}

// Every state has its own shape, so it can be told without its color.
func TestMarksDiffer(t *testing.T) {
	r := &renderer{scale: 2, pal: darkPalette}
	seen := map[string]stateLook{}
	for l := lookBlocked; l <= lookIdle; l++ {
		img := image.NewRGBA(image.Rect(0, 0, 40, 40))
		r.mark(img, l, 10, 10, 6, color.RGBA{255, 255, 255, 255})
		if other, ok := seen[string(img.Pix)]; ok {
			t.Errorf("states %d and %d draw the same", l, other)
		}
		seen[string(img.Pix)] = l
	}
}

func TestThemeColors(t *testing.T) {
	var tc termColors
	for _, reply := range []string{"10;rgb:e7/d7/c6", "11;rgb:1c/20/26", "4;1;rgb:d6/67/4f", "4;5;rgb:b7/7d/96", "4;4;rgb:71/8f/c6"} {
		if !tc.apply(reply) {
			t.Fatalf("%s wasn't taken", reply)
		}
	}
	p := tc.palette("terminal")
	if p.red != rgb(0xd6, 0x67, 0x4f) || p.magenta != rgb(0xb7, 0x7d, 0x96) || p.blue != rgb(0x71, 0x8f, 0xc6) {
		t.Errorf("the theme's colors aren't used: %+v", p)
	}
	if p.green != darkPalette.green || p.yellow != darkPalette.yellow {
		t.Errorf("a color the terminal didn't give should fall back: %+v", p)
	}
	if !tc.complete() {
		t.Error("a terminal that answers for some colors shouldn't hold up the first frame")
	}
}

func TestAtALimitIsPaused(t *testing.T) {
	a := Agent{State: stIdle, Activity: limitActivity + "3:45pm"}
	if l := lookOf(a); l != lookIdle {
		t.Errorf("got look %d, want idle: it isn't done", l)
	}
}
