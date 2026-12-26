package main

// Plumage's look (github.com/travelingflwr/plumage, STYLE.md), drawn. An
// agent is in one of five states, each with a shape and a color of its own,
// so color never says it alone. The colors are the terminal theme's.

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
)

type stateLook int

const (
	lookBlocked stateLook = iota // ◆ needs you
	lookTrouble                  // ✖
	lookDone                     // ●
	lookWorking                  // ◐
	lookIdle                     // ○
)

// lookOf is the state an agent shows. A finished turn is done, or trouble
// when its card leads with an error; an ended session is idle.
func lookOf(a Agent) stateLook {
	switch a.State {
	case stWaiting:
		return lookBlocked
	case stWorking:
		return lookWorking
	case stIdle:
		if atLimit(a.State, a.Activity) {
			return lookIdle // paused until the limit resets
		}
		if a.Card != nil && len(a.Card.Points) > 0 && leadPoint(*a.Card).Kind == "error" {
			return lookTrouble
		}
		return lookDone
	}
	return lookIdle
}

// loud is whether a state wants a person, and so may have a fill of color.
func (l stateLook) loud() bool { return l == lookBlocked || l == lookTrouble }

func (r *renderer) stateColor(l stateLook) color.RGBA {
	switch l {
	case lookBlocked:
		return r.pal.magenta
	case lookTrouble:
		return r.pal.red
	case lookDone:
		return r.pal.green
	case lookWorking:
		return r.pal.yellow
	}
	return r.pal.blue
}

// inkOn is what reads best on a fill: the theme's background or its text.
func (r *renderer) inkOn(fill color.RGBA) color.RGBA {
	if contrast(r.pal.bg, fill) >= contrast(r.pal.text, fill) {
		return r.pal.bg
	}
	return r.pal.text
}

func contrast(a, b color.RGBA) float64 {
	x, y := luminance(a)+0.05, luminance(b)+0.05
	return math.Max(x, y) / math.Min(x, y)
}

// mark draws a state's shape, about 2*rad across, centered at (cx, cy).
func (r *renderer) mark(img *image.RGBA, l stateLook, cx, cy, rad float64, col color.RGBA) {
	p := r.path(img)
	switch l {
	case lookBlocked:
		d := rad * 1.15
		p.poly([][2]float64{{cx, cy - d}, {cx + d, cy}, {cx, cy + d}, {cx - d, cy}})
	case lookTrouble:
		// A plus turned an eighth, as one outline: two crossing bars.
		n, f := rad*0.3, rad*1.05
		pts := [][2]float64{{-n, -f}, {n, -f}, {n, -n}, {f, -n}, {f, n}, {n, n}, {n, f}, {-n, f}, {-n, n}, {-f, n}, {-f, -n}, {-n, -n}}
		for i, q := range pts {
			pts[i] = [2]float64{cx + (q[0]-q[1])*math.Sqrt2/2, cy + (q[0]+q[1])*math.Sqrt2/2}
		}
		p.poly(pts)
	case lookDone:
		p.poly(arc(nil, cx, cy, rad*0.95, 0, 2*math.Pi))
	default:
		w := math.Max(1.1, rad*0.24)
		p.poly(arc(nil, cx, cy, rad, 0, 2*math.Pi))
		p.poly(reversed(arc(nil, cx, cy, rad-w, 0, 2*math.Pi)))
		if l == lookWorking {
			p.poly(arc(nil, cx, cy, rad-w, math.Pi/2, 3*math.Pi/2)) // the left half
		}
	}
	p.fill(col)
}

// outline is a rounded box's thin border.
func (r *renderer) outline(img *image.RGBA, x0, y0, x1, y1, rad float64, col color.RGBA) {
	p := r.path(img)
	p.poly(roundRect(x0, y0, x1, y1, rad))
	p.poly(reversed(roundRect(x0+1, y0+1, x1-1, y1-1, rad-1)))
	p.fill(col)
}

// set takes a theme's colors from a list of hex, for `agentpad render`.
func (tc *termColors) set(list string) error {
	parts := strings.Split(list, ",")
	if len(parts) != 7 {
		return fmt.Errorf("--colors wants fg,bg,red,green,yellow,blue,magenta")
	}
	var c [7]color.RGBA
	for i, p := range parts {
		v, ok := parseHex(strings.TrimSpace(p))
		if !ok {
			return fmt.Errorf("--colors: %q isn't a hex color", p)
		}
		c[i] = v
	}
	tc.fg, tc.bg, tc.blue = c[0], c[1], c[5]
	tc.hasFg, tc.hasBg, tc.hasBlue = true, true, true
	for n, i := range map[int]int{1: 2, 2: 3, 3: 4, 5: 6} {
		tc.ansi[n], tc.hasAnsi[n] = c[i], true
	}
	return nil
}
