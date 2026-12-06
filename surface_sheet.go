package main

// The approval sheet drawn from its live surface instead of by hand, when
// AGENTPAD_SURFACES=on. Everything around the drawing stays the classic
// sheet's: answered elsewhere, Claude moving on, the deadline, Escape. What
// the buttons are, when they wake and what asks "are you sure?" come from
// the surface's actions, as they do in Rune and in Nod.
//
// A request the surface can't show whole (too long, or too tall for the
// pane) falls back to the classic sheet, which scrolls.

import (
	"encoding/json"
	"fmt"
	"image"
	"os"
	"strings"
	"syscall"
	"time"
)

func surfacesOn() bool { return os.Getenv("AGENTPAD_SURFACES") == "on" }

// runSurfaceSheet answers req on screen s. handled is false when the surface
// can't show this request, and the caller should draw the classic sheet.
func runSurfaceSheet(s *screen, req approvalRequest, resPath string, answer func(decision, note string)) (handled bool, err error) {
	api := toAPIRequest(openRequest{req: req, opened: time.Now()})
	if api.Truncated || api.Surface == nil {
		return false, nil
	}
	raw, err := json.Marshal(api.Surface)
	if err != nil {
		return false, nil
	}
	sd, err := loadSurfaceDrawing(raw)
	if err != nil {
		return false, nil
	}

	// Tall enough for both steps, or not at all.
	need := func() float64 {
		r := s.renderer()
		h := sd.naturalH(r, s.widthPt())
		for name, a := range sd.actions {
			if a.Confirm != nil {
				sd.confirming = name
				h = max(h, sd.naturalH(r, s.widthPt()))
				sd.confirming = ""
			}
		}
		return h
	}
	fitLayer(s, need())
	s.recheck()
	if need() > s.heightPt()+1 {
		return false, nil
	}

	opened := time.Now() // or when "are you sure?" was asked
	wake := func(now time.Time) bool {
		changed := false
		for name, a := range sd.actions {
			after := a.ArmAfter
			if sd.confirming == name && a.Confirm != nil {
				after = a.Confirm.ArmAfter
			}
			asleep := now.Sub(opened) < parseArm(after)
			if sd.asleep[name] != asleep {
				sd.asleep[name], changed = asleep, true
			}
		}
		return changed
	}
	wake(opened)

	draw := func() {
		s.begin()
		s.background()
		key := fmt.Sprint(s.ws, s.pal, sd.confirming, sd.asleep, sd.dim, sd.gone)
		s.show("sheet", key, 1, s.ws.rows, 0, func() *image.RGBA {
			img := s.canvas(s.heightPt())
			sd.draw(s.renderer(), img, s.widthPt(), s.heightPt())
			return img
		})
		s.end()
	}
	draw()

	press := func(name string) bool {
		a, ok := sd.actions[name]
		if !ok || sd.asleep[name] {
			return false
		}
		if a.Confirm != nil && sd.confirming != name {
			sd.confirming, sd.dim = name, false
			opened = time.Now()
			wake(opened)
			draw()
			return false
		}
		if a.Answer == "" { // an event, not an answer: nothing for a sheet to do
			return false
		}
		answer(a.Answer, "")
		return true
	}

	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	watch := newTranscriptWatch(req.Transcript, req.Tool, req.Input)
	watch.answered() // read the history
	start := time.Now()
	closeIn := time.Time{}

	for {
		select {
		case <-s.quit:
			return true, nil
		case <-s.winch:
			s.resize()
			draw()
		case <-s.snapSig:
			s.saveSnapshot("sheet")
		case <-tick.C:
			s.recheck()
			now := time.Now()
			if !closeIn.IsZero() {
				if now.After(closeIn) {
					return true, nil
				}
				continue
			}
			changed := wake(now)
			// A flashing notice blinks for a while, then stays lit.
			if dim := sd.confirming == "" && now.Sub(start) < flashFor && !sd.dim; dim != sd.dim {
				sd.dim, changed = dim, true
			}
			switch {
			case watch.answered():
				sd.gone = "Answered in the terminal"
			case fileExists(resPath):
				sd.gone = "Answered in Activity"
				if via := resultVia(resPath); via != "" {
					sd.gone = "Answered on " + via
				}
			case req.HookPID > 0 && syscall.Kill(req.HookPID, 0) != nil:
				sd.gone = "Claude moved on"
			case now.After(req.Deadline):
				sd.gone = "Timed out: answer in the terminal"
			}
			if sd.gone != "" {
				closeIn, changed = now.Add(900*time.Millisecond), true
			}
			if changed {
				draw()
			}
		case ev, open := <-s.events:
			if !open {
				return true, nil
			}
			if s.event(ev) {
				draw()
				continue
			}
			if sd.gone != "" {
				continue
			}
			if ev.key.is(keyEscape, 0) {
				answer("terminal", "")
				return true, nil
			}
			name := ""
			if ev.click != nil {
				x, y := s.clickPt(ev.click)
				for _, h := range sd.hits {
					if x >= h.x0 && x <= h.x1 && y >= h.y0 && y <= h.y1 {
						name = h.action
					}
				}
			} else if ev.key.mods&^modShift == 0 {
				name = sd.keyAction(ev.key.code)
			}
			if name != "" && press(name) {
				return true, nil
			}
		}
	}
}

// keyAction is the action a key presses: a button's key (or, while it asks
// "are you sure?", the confirm key), or Enter for an action that allows it.
func (s *surfaceDrawing) keyAction(code rune) string {
	drawn := map[string]bool{} // a button that isn't showing can't be pressed
	for _, h := range s.hits {
		drawn[h.action] = true
	}
	for _, c := range s.comps {
		if c["component"] != "Button" {
			continue
		}
		name := s.actionOf(c)
		if !drawn[name] {
			continue
		}
		a, ok := s.actions[name]
		if !ok {
			continue
		}
		_, key := s.buttonLabel(c)
		if key != "" && (code == rune(key[0]) || code == rune(strings.ToUpper(key)[0])) {
			return name
		}
		if code == keyEnter && a.Enter && s.confirming == "" {
			return name
		}
	}
	return ""
}

// parseArm is "3s", "1.2s" or "600ms" as a duration; anything else is none.
func parseArm(v string) time.Duration {
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0
	}
	return min(d, time.Minute)
}
