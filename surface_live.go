package main

// Live surfaces anyone can drive: an agent, a script, a build. A surface is
// shown once, then kept current with A2UI 1.0 updateDataModel messages; its
// view is never sent again. What the person presses comes back as A2UI
// action messages.
//
//   agentpad surface show FILE        show a surface in a pane beside yours; prints its id
//   agentpad surface update [FILE|-]  apply updateDataModel messages (one JSON per line)
//   agentpad surface wait ID          wait for the next press, and print it as an A2UI action
//   agentpad surface pane ID          the pane itself (show starts it)
//
// A surface lives in the state folder: surfaces/ID.json (the document, with
// its data as it is now) and surfaces/ID.events (what was pressed, one A2UI
// action per line). Updates rewrite the document whole, so the pane only ever
// reads a complete one.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func surfacesDir() string { return filepath.Join(stateDir(), "surfaces") }

func liveSurfacePath(id string) string { return filepath.Join(surfacesDir(), safeName(id)+".json") }

func liveSurfaceEventsPath(id string) string {
	return filepath.Join(surfacesDir(), safeName(id)+".events")
}

func runSurfaceLive(cmd string, args []string) error {
	switch cmd {
	case "show":
		if len(args) != 1 {
			return fmt.Errorf("usage: agentpad surface show FILE")
		}
		return surfaceShow(args[0])
	case "update":
		in := io.Reader(os.Stdin)
		if len(args) == 1 && args[0] != "-" {
			f, err := os.Open(args[0])
			if err != nil {
				return err
			}
			defer f.Close()
			in = f
		}
		return surfaceUpdates(in)
	case "wait":
		if len(args) < 1 {
			return fmt.Errorf("usage: agentpad surface wait ID [SECONDS]")
		}
		limit := 0.0
		if len(args) == 2 {
			limit, _ = strconv.ParseFloat(args[1], 64)
		}
		return surfaceWait(args[0], time.Duration(limit*float64(time.Second)))
	case "pane":
		if len(args) != 1 {
			return fmt.Errorf("usage: agentpad surface pane ID")
		}
		s, done, err := openScreen("")
		if err != nil {
			return err
		}
		defer done()
		return runSurfacePane(s, args[0])
	}
	return fmt.Errorf("unknown surface command %q", cmd)
}

func surfaceShow(file string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if _, err := loadSurfaceDrawing(raw); err != nil {
		return err // refuse it now, not as a blank pane
	}
	var doc map[string]any
	json.Unmarshal(raw, &doc)
	id, _ := doc["id"].(string)
	if safeName(id) == "" {
		id = fmt.Sprintf("surface-%d", time.Now().Unix())
		doc["id"] = id
	}
	if err := os.MkdirAll(surfacesDir(), 0o700); err != nil {
		return err
	}
	doc["opened"] = time.Now().UTC().Format(time.RFC3339Nano)
	out, _ := json.Marshal(doc)
	if err := writeAtomic(liveSurfacePath(id), out); err != nil {
		return err
	}
	os.Remove(liveSurfaceEventsPath(id))
	self, err := selfPath()
	if err != nil {
		return err
	}
	session, me := rexSession(), os.Getenv("REX_BLOCK")
	if session == "" || me == "" {
		return fmt.Errorf("not in a Rex pane: run `agentpad surface pane %s` where it should show", id)
	}
	title, _ := doc["title"].(string)
	layout := map[string]any{"block": map[string]any{"flavor": "com.superlogical.terminal.shell", "label": orDefault(title, id),
		"options": map[string]any{"command": paneCommand(self, "surface", "pane", id)}}}
	if err := rexAPI("", "session.new_split", map[string]any{"session_id": session, "anchor_id": me,
		"direction": "horizontal", "side": "after", "ratio": 0.55, "layout": layout}, nil); err != nil {
		return err
	}
	fmt.Println(id)
	return nil
}

// updateMessage is an A2UI 1.0 updateDataModel message.
type updateMessage struct {
	Version string `json:"version"`
	Update  *struct {
		SurfaceID string          `json:"surfaceId"`
		Path      string          `json:"path"`
		Value     json.RawMessage `json:"value"`
	} `json:"updateDataModel"`
}

// surfaceUpdates applies every message it's given, and each surface is
// written once: what one call changes lands as one change, never half of it.
func surfaceUpdates(in io.Reader) error {
	sc := bufio.NewScanner(io.LimitReader(in, 16<<20))
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	type change struct {
		path  string
		value any
	}
	var order []string
	changes := map[string][]change{}
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m updateMessage
		if err := json.Unmarshal(line, &m); err != nil || m.Update == nil {
			return fmt.Errorf("line %d isn't an updateDataModel message", n)
		}
		var value any
		if err := json.Unmarshal(m.Update.Value, &value); err != nil {
			return fmt.Errorf("line %d: value isn't JSON", n)
		}
		id := m.Update.SurfaceID
		if _, ok := changes[id]; !ok {
			order = append(order, id)
		}
		changes[id] = append(changes[id], change{m.Update.Path, value})
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for _, id := range order {
		err := withSurface(id, func(data any) (any, error) {
			for _, c := range changes[id] {
				var err error
				if data, err = setPointer(data, c.path, c.value); err != nil {
					return nil, err
				}
			}
			return data, nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// withSurface changes a shown surface's data and rewrites the document whole.
func withSurface(id string, change func(data any) (any, error)) error {
	p := liveSurfacePath(id)
	unlock, err := lockPath(p)
	if err != nil {
		return err
	}
	defer unlock()
	raw, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("no surface %q is showing", id)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	data, err := change(doc["data"])
	if err != nil {
		return fmt.Errorf("%s: %v", id, err)
	}
	doc["data"] = data
	out, _ := json.Marshal(doc)
	return writeAtomic(p, out)
}

// setPointer returns root with the value at JSON Pointer path replaced
// (removed when value is nil). Objects are made along the way; arrays take an
// index or "-" to append.
func setPointer(root any, path string, value any) (any, error) {
	if path == "" || path == "/" {
		if value == nil {
			return map[string]any{}, nil
		}
		return value, nil
	}
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("path %q should start with /", path)
	}
	parts := strings.Split(path[1:], "/")
	for i := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(parts[i], "~1", "/"), "~0", "~")
	}
	var set func(node any, parts []string) (any, error)
	set = func(node any, parts []string) (any, error) {
		key, rest := parts[0], parts[1:]
		switch n := node.(type) {
		case []any:
			i := len(n)
			if key != "-" {
				var err error
				if i, err = strconv.Atoi(key); err != nil || i < 0 || i > len(n) {
					return nil, fmt.Errorf("no item %q", key)
				}
			}
			if len(rest) == 0 {
				switch {
				case value == nil && i < len(n):
					return append(n[:i:i], n[i+1:]...), nil
				case value == nil:
					return n, nil
				case i == len(n):
					return append(n, value), nil
				}
				n[i] = value
				return n, nil
			}
			if i == len(n) {
				n = append(n, nil)
			}
			child, err := set(n[i], rest)
			n[i] = child
			return n, err
		default:
			m, ok := node.(map[string]any)
			if !ok {
				m = map[string]any{}
			}
			if len(rest) == 0 {
				if value == nil {
					delete(m, key)
				} else {
					m[key] = value
				}
				return m, nil
			}
			child, err := set(m[key], rest)
			m[key] = child
			return m, err
		}
	}
	return set(root, parts)
}

// lockPath holds an exclusive lock beside path until unlock is called.
func lockPath(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// surfaceAction is what goes back when something is pressed: an A2UI 1.0
// action message.
func surfaceActionMessage(id, name string, ctx map[string]any) []byte {
	if ctx == nil {
		ctx = map[string]any{}
	}
	out, _ := json.Marshal(map[string]any{"version": "1.0", "action": map[string]any{
		"name": name, "surfaceId": id, "timestamp": time.Now().UTC().Format(time.RFC3339), "context": ctx}})
	return out
}

func surfaceWait(id string, limit time.Duration) error {
	p := liveSurfaceEventsPath(id)
	start := int64(0)
	if st, err := os.Stat(p); err == nil {
		start = st.Size() // only presses from now on
	}
	if _, err := os.Stat(liveSurfacePath(id)); err != nil {
		return fmt.Errorf("no surface %q is showing", id)
	}
	deadline := time.Time{}
	if limit > 0 {
		deadline = time.Now().Add(limit)
	}
	for {
		if f, err := os.Open(p); err == nil {
			f.Seek(start, io.SeekStart)
			line, err := bufio.NewReader(f).ReadString('\n')
			f.Close()
			if err == nil {
				fmt.Print(line)
				return nil
			}
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return fmt.Errorf("nothing was pressed")
		}
		if _, err := os.Stat(liveSurfacePath(id)); err != nil {
			if f, err := os.Open(p); err == nil { // one last look
				f.Seek(start, io.SeekStart)
				line, err := bufio.NewReader(f).ReadString('\n')
				f.Close()
				if err == nil {
					fmt.Print(line)
					return nil
				}
			}
			return fmt.Errorf("the surface was closed with nothing pressed")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func appendSurfaceEvent(id string, msg []byte) {
	f, err := os.OpenFile(liveSurfaceEventsPath(id), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(msg, '\n'))
	f.Close()
}

// runSurfacePane shows surface id and keeps it current. Updates replace its
// data and nothing else: scroll, an "are you sure?" and buttons still asleep
// all stay as they were. A press of an action with an answer ends it.
func runSurfacePane(s *screen, id string) error {
	defer closeSurface(id)
	p := liveSurfacePath(id)
	raw, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("no surface %q", id)
	}
	sd, err := loadSurfaceDrawing(raw)
	if err != nil {
		return err
	}
	stamp := func() string {
		st, err := os.Stat(p)
		if err != nil {
			return ""
		}
		return st.ModTime().String() + fmt.Sprint(st.Size())
	}
	seen, dataKey := stamp(), ""
	reload := func() bool {
		raw, err := os.ReadFile(p)
		if err != nil {
			return false
		}
		var doc struct {
			Data any `json:"data"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return false
		}
		key, _ := json.Marshal(doc.Data)
		if string(key) == dataKey {
			return false
		}
		sd.data, dataKey = doc.Data, string(key)
		return true
	}
	reload()

	opened := time.Now()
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

	scroll := 0.0
	draw := func() {
		r := s.renderer()
		pinned := sd.comps["root"]["justify"] == "spaceBetween"
		if !pinned {
			scroll = max(0, min(scroll, sd.naturalH(r, s.widthPt())-s.heightPt()))
		}
		minute := time.Now().Truncate(30 * time.Second)
		s.begin()
		s.background()
		key := fmt.Sprint(s.ws, s.pal, dataKey, sd.confirming, sd.asleep, sd.gone, scroll, minute)
		s.show("surface", key, 1, s.ws.rows, 0, func() *image.RGBA {
			img := s.canvas(s.heightPt())
			if pinned {
				sd.draw(s.renderer(), img, s.widthPt(), s.heightPt())
			} else {
				sd.drawAt(s.renderer(), img, s.widthPt(), s.heightPt(), -scroll)
			}
			return img
		})
		s.end()
	}
	draw()

	// press returns true when the surface is done.
	press := func(name string, ctx map[string]any) bool {
		a, ok := sd.actions[name]
		if !ok || sd.asleep[name] {
			return false
		}
		if a.Confirm != nil && sd.confirming != name {
			sd.confirming = name
			opened = time.Now()
			wake(opened)
			draw()
			return false
		}
		appendSurfaceEvent(id, surfaceActionMessage(id, name, ctx))
		if a.Answer == "" {
			return false
		}
		sd.gone = "Sent: " + orDefault(a.Label, name)
		draw()
		return true
	}

	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	closeIn := time.Time{}
	for {
		select {
		case <-s.quit:
			return nil
		case <-s.winch:
			s.resize()
			draw()
		case <-s.snapSig:
			s.saveSnapshot("surface")
		case <-tick.C:
			s.recheck()
			now := time.Now()
			if !closeIn.IsZero() {
				if now.After(closeIn) {
					return nil
				}
				continue
			}
			changed := wake(now)
			if _, err := os.Stat(p); err != nil { // answered on the phone, say
				sd.gone = "Answered elsewhere"
				closeIn = now.Add(900 * time.Millisecond)
				draw()
				continue
			}
			if st := stamp(); st != seen {
				seen = st
				changed = reload() || changed
			}
			if changed {
				draw()
			}
		case ev, ok := <-s.events:
			if !ok {
				return nil
			}
			if s.event(ev) {
				draw()
				continue
			}
			if !closeIn.IsZero() {
				continue
			}
			done := false
			switch {
			case ev.click != nil:
				x, y := s.clickPt(ev.click)
				for _, h := range sd.hits {
					if x >= h.x0 && x <= h.x1 && y >= h.y0 && y <= h.y1 {
						done = press(h.action, h.context)
						break
					}
				}
			case ev.scroll != 0:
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
			case ev.key.is('q', 0) || ev.key.is(keyEscape, 0) && sd.confirming == "":
				return nil
			case ev.key.is(keyEscape, 0):
				sd.confirming = "" // back out of "are you sure?"
				wake(time.Now())
				draw()
			case ev.key.mods&^modShift == 0:
				if name := sd.keyAction(ev.key.code); name != "" {
					done = press(name, nil)
				}
			}
			if done {
				closeIn = time.Now().Add(900 * time.Millisecond)
			}
		}
	}
}

// closeSurface takes a surface off every screen: the Mac pane sees its
// document go and closes, and serve stops sending it to Gadwall. Its events stay,
// for a wait that's still reading them.
func closeSurface(id string) {
	os.Rename(liveSurfacePath(id), liveSurfacePath(id)+".closed")
}

// openSurfaces are the live surfaces showing now, oldest first, for Gadwall.
func openSurfaces() []json.RawMessage {
	paths, _ := filepath.Glob(filepath.Join(surfacesDir(), "*.json"))
	type entry struct {
		raw json.RawMessage
		t   time.Time
	}
	var all []entry
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) > 1<<20 {
			continue
		}
		if _, err := loadSurfaceDrawing(raw); err != nil {
			continue
		}
		var head struct {
			Opened string `json:"opened"`
		}
		json.Unmarshal(raw, &head)
		t, _ := time.Parse(time.RFC3339Nano, head.Opened)
		all = append(all, entry{raw, t})
	}
	slices.SortStableFunc(all, func(a, b entry) int { return a.t.Compare(b.t) })
	out := make([]json.RawMessage, 0, len(all))
	for _, e := range all {
		out = append(out, e.raw)
	}
	return out
}

// handleSurfaceAction is a press on the phone: the same A2UI action a press
// on the Mac sends. An action that asks "are you sure?" must come confirmed;
// one with an answer closes the surface everywhere.
func (s *server) handleSurfaceAction(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("id")
	var in struct {
		Name    string         `json:"name"`
		Context map[string]any `json:"context"`
		Confirm bool           `json:"confirm"`
	}
	if safeName(id) != id || json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	raw, err := os.ReadFile(liveSurfacePath(id))
	if err != nil {
		writeJSON(w, http.StatusGone, map[string]string{"error": "that's closed now", "gone": "Closed on the Mac"})
		return
	}
	var doc struct {
		Actions map[string]surfaceAction `json:"actions"`
	}
	json.Unmarshal(raw, &doc)
	a, ok := doc.Actions[in.Name]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no such action"})
		return
	}
	if a.Confirm != nil && !in.Confirm {
		writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": "confirm it first", "confirm": a.Confirm.Ask})
		return
	}
	appendSurfaceEvent(id, surfaceActionMessage(id, in.Name, in.Context))
	if a.Answer != "" {
		closeSurface(id)
	}
	logRemote(map[string]any{"event": "surface", "device_id": d.ID, "device": d.Name, "surface": id, "action": in.Name})
	go s.refresh()
	writeJSON(w, http.StatusOK, map[string]string{"ok": "sent"})
}
