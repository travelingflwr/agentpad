package main

// The agent board pane drawn from its live surface, when
// AGENTPAD_SURFACES=on. The surface says what's there and that a row opens
// its agent; this pane does the opening (focusing the agent's Rex pane),
// keeps the data fresh, and scrolls when the board is taller than the pane.

import (
	"encoding/json"
	"fmt"
	"image"
	"os"
	"strings"
	"time"
)

func runSurfaceBoard(s *screen) error {
	host, _ := os.Hostname()
	host = strings.Split(host, ".")[0]
	var sd *surfaceDrawing
	var docKey string
	load := func() {
		raw, _ := json.Marshal(boardSurface(buildSnapshot(host), time.Now()))
		if string(raw) == docKey {
			return // the same board: keep this one, and where its rows were drawn
		}
		if d, err := loadSurfaceDrawing(raw); err == nil {
			sd, docKey = d, string(raw)
		}
	}
	load()
	if sd == nil {
		return fmt.Errorf("the board surface didn't load")
	}

	scroll, status, statusUntil := 0.0, "", time.Time{}
	var queued *queuedSend // a suggestion waiting out its Undo
	draw := func() {
		r := s.renderer()
		h := sd.naturalH(r, s.widthPt())
		scroll = max(0, min(scroll, h-s.heightPt()))
		sd.gone = ""
		minute := time.Now().Truncate(30 * time.Second) // "2m" moves on
		s.begin()
		s.background()
		key := fmt.Sprint(s.ws, s.pal, docKey, scroll, minute, status)
		s.show("board", key, 1, s.ws.rows, 0, func() *image.RGBA {
			img := s.canvas(s.heightPt())
			sd.drawAt(s.renderer(), img, s.widthPt(), s.heightPt(), -scroll)
			if status != "" {
				rr := s.renderer()
				w := rr.width(rr.clean(status, true), 12.5, true) + 28
				x0, y0 := (s.widthPt()-w)/2, s.heightPt()-sheetPad-28
				rr.fillRoundRect(img, x0, y0, x0+w, y0+28, 14, rr.tinted(rr.pal.text, 0.12))
				rr.text(img, status, x0+14, y0+18.5, 12.5, true, rr.pal.text, 0)
			}
			return img
		})
		s.end()
	}
	say := func(m string) { status, statusUntil = m, time.Now().Add(3*time.Second) }
	open := func(ctx map[string]any) {
		id, _ := ctx["session"].(string)
		for _, a := range loadAgents() {
			if a.SessionID != id {
				continue
			}
			if a.RexSession == "" || a.RexBlock == "" {
				say("That session isn't in Rex")
			} else if err := focusBlock("", a.RexSession, a.RexBlock); err != nil {
				say("Couldn't find its pane")
			} else if err := showBlock(rexSession(), a.RexSession, a.RexBlock); err != nil {
				say("Rex didn't switch to it: " + err.Error())
			}
			return
		}
		say("That agent has gone")
	}
	send := func(ctx map[string]any) {
		id, _ := ctx["session"].(string)
		i, _ := ctx["index"].(float64)
		q, err := queueSuggestion(id, int(i), time.Now())
		if err != nil {
			say(err.Error())
			return
		}
		queued = &q
		status, statusUntil = q.sending(), q.At.Add(time.Second)
	}

	pruneAgents(loadAgents(), time.Now())
	draw()
	dirStamp := stampDir()
	poll := time.NewTicker(400 * time.Millisecond)
	defer poll.Stop()
	slow := time.NewTicker(15 * time.Second)
	defer slow.Stop()

	for {
		select {
		case <-s.quit:
			return nil
		case <-s.winch:
			s.resize()
			draw()
		case <-s.snapSig:
			s.saveSnapshot("board")
		case <-poll.C:
			s.recheck()
			changed := false
			if queued != nil && queued.due(time.Now()) {
				q := *queued
				queued = nil
				if err := q.send(); err != nil {
					say(err.Error())
				} else {
					say("Sent to " + q.Project)
				}
				changed = true
			}
			if st := stampDir(); st != dirStamp {
				dirStamp, changed = st, true
				load()
			}
			if status != "" && time.Now().After(statusUntil) {
				status, changed = "", true
			}
			if changed {
				draw()
			}
		case <-slow.C:
			agents := loadAgents()
			pruneAgents(agents, time.Now())
			markGone(agents)
			load()
			draw()
		case ev, ok := <-s.events:
			if !ok {
				return nil
			}
			if s.event(ev) {
				draw()
				continue
			}
			if ev.click != nil {
				x, y := s.clickPt(ev.click)
				// A suggestion's button wins where it meets its row's edge.
				var hit *surfaceHit
				for i, h := range sd.hits {
					if x < h.x0 || x > h.x1 || y < h.y0 || y > h.y1 || (h.action != "send" && h.action != "open") {
						continue
					}
					if hit == nil || h.action == "send" {
						hit = &sd.hits[i]
					}
				}
				if hit != nil {
					if hit.action == "send" {
						send(hit.context)
					} else {
						open(hit.context)
					}
					draw()
				}
				continue
			}
			if ev.scroll != 0 {
				switch ev.scroll {
				case wheelDown, lineDown:
					scroll += 40
				case pageDown, scrollBottom:
					scroll += s.heightPt() * 0.8
				case wheelUp, lineUp:
					scroll -= 40
				default:
					scroll -= s.heightPt() * 0.8
				}
				draw()
				continue
			}
			if k := ev.key; queued != nil && (k.is(keyEscape, 0) || k.is('u', 0)) {
				queued = nil
				say("Not sent")
				draw()
				continue
			}
			if k := ev.key; k.is('q', 0) || k.is(keyEscape, 0) || k.is('c', modCtrl) {
				return nil
			}
		}
	}
}
