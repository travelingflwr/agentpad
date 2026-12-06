package main

// Drawing a live surface with agentpad's own drawing code: the second
// renderer for catalog live-surfaces/1, after Rune's. It knows the catalog's
// kinds and how actions behave, and nothing about approval sheets.
//
// The drawing code places text and boxes at points, so this brings a small
// layout: a Column stacks its children, a Row puts them side by side, and a
// Column that justifies spaceBetween pins its last child to the bottom.

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"strings"
	"time"
)

var surfaceKinds = map[string]bool{"Column": true, "Row": true, "Text": true, "Button": true, "Notice": true, "Diff": true, "Divider": true, "List": true, "Dot": true}

type surfaceDrawing struct {
	data    any
	comps   map[string]map[string]any
	actions map[string]surfaceAction
	// confirming is the action asking "are you sure?"; asleep holds actions
	// whose buttons haven't woken yet; dim is the flashing Notice's off beat.
	confirming string
	asleep     map[string]bool
	dim        bool
	// gone says why the surface is closing on its own; its buttons give way
	// to it. hits are where the last drawing put each button, for clicks.
	gone string
	hits []surfaceHit
	// scope is the List item being drawn: paths without a leading / read it.
	scope any
}

type surfaceHit struct {
	action         string
	context        map[string]any // the event's context, read where the button was drawn
	x0, y0, x1, y1 float64
}

func loadSurfaceDrawing(raw []byte) (*surfaceDrawing, error) {
	var doc struct {
		Data any `json:"data"`
		View struct {
			CatalogID string           `json:"catalogId"`
			Compact   []map[string]any `json:"compact"`
		} `json:"view"`
		Actions map[string]surfaceAction `json:"actions"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("the surface isn't JSON: %v", err)
	}
	if doc.View.CatalogID != "live-surfaces/1" {
		return nil, fmt.Errorf("this renderer draws catalog live-surfaces/1, not %q", doc.View.CatalogID)
	}
	s := &surfaceDrawing{data: doc.Data, comps: map[string]map[string]any{}, actions: doc.Actions, asleep: map[string]bool{}}
	for _, c := range doc.View.Compact {
		id, _ := c["id"].(string)
		kind, _ := c["component"].(string)
		if id == "" {
			return nil, fmt.Errorf("a component has no id")
		}
		if !surfaceKinds[kind] {
			return nil, fmt.Errorf("%s: %q isn't in the catalog", id, kind)
		}
		s.comps[id] = c
	}
	if s.comps["root"] == nil {
		return nil, fmt.Errorf("the view has no root")
	}
	return s, nil
}

// get is a property's value: a literal, or {"@path": "/a/b"} into the data.
func (s *surfaceDrawing) get(c map[string]any, key string) any {
	v := c[key]
	if m, ok := v.(map[string]any); ok {
		if p, ok := m["@path"].(string); ok {
			if !strings.HasPrefix(p, "/") {
				return jsonPointer(s.scope, "/"+p)
			}
			return jsonPointer(s.data, p)
		}
	}
	return v
}

func (s *surfaceDrawing) str(c map[string]any, key string) string {
	if key == "text" && c["format"] == "ago" { // an RFC 3339 time, shown as "2m"
		if v, _ := s.get(c, key).(string); v != "" {
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				return agoText(time.Now(), t)
			}
		}
	}
	switch v := s.get(c, key).(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func jsonPointer(v any, p string) any {
	if p == "" || p == "/" {
		return v
	}
	for _, part := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch t := v.(type) {
		case map[string]any:
			v = t[part]
		case []any:
			var i int
			if _, err := fmt.Sscan(part, &i); err != nil || i < 0 || i >= len(t) {
				return nil
			}
			v = t[i]
		default:
			return nil
		}
	}
	return v
}

// shown is whether a component is drawn: visible, literal or bound to the
// data, is false for "not now". Absent means shown.
func (s *surfaceDrawing) shown(id string) bool {
	c := s.comps[id]
	if c == nil {
		return false
	}
	if _, ok := c["visible"]; !ok {
		return true
	}
	switch v := s.get(c, "visible").(type) {
	case bool:
		return v
	case nil:
		return false
	case string:
		return v != "" && v != "false"
	case float64:
		return v != 0
	}
	return true
}

// kids are a component's children that are shown now.
func (s *surfaceDrawing) kids(c map[string]any) []string {
	var out []string
	for _, k := range children(c) {
		if s.shown(k) {
			out = append(out, k)
		}
	}
	return out
}

func children(c map[string]any) []string {
	var out []string
	if a, ok := c["children"].([]any); ok {
		for _, k := range a {
			if id, ok := k.(string); ok {
				out = append(out, id)
			}
		}
	}
	return out
}

// eventContext is a button's event context, with paths read now (in a List,
// from the item the button was drawn for).
func (s *surfaceDrawing) eventContext(c map[string]any) map[string]any {
	a, _ := c["action"].(map[string]any)
	ev, _ := a["event"].(map[string]any)
	ctx, _ := ev["context"].(map[string]any)
	if len(ctx) == 0 {
		return nil
	}
	out := map[string]any{}
	for k := range ctx {
		out[k] = s.get(ctx, k)
	}
	return out
}

func (s *surfaceDrawing) actionOf(c map[string]any) string {
	a, _ := c["action"].(map[string]any)
	ev, _ := a["event"].(map[string]any)
	name, _ := ev["name"].(string)
	return name
}

// toneColor is the theme: what each tone looks like here.
func toneColor(r *renderer, tone string) color.RGBA {
	switch tone {
	case "muted":
		return r.pal.gray
	case "accent":
		return r.pal.accent
	case "success":
		return r.green()
	case "warning", "attention":
		return r.amber()
	case "error":
		return r.red()
	}
	return r.pal.text
}

func tone(c map[string]any) string {
	t, _ := c["tone"].(string)
	return t
}

// toneOf is a component's tone, literal or bound to the data.
func (s *surfaceDrawing) toneOf(c map[string]any) string {
	t, _ := s.get(c, "tone").(string)
	return t
}

const surfaceGap = 12.0

// lay draws component id at x, y in width w, or only measures it when img
// is nil, and returns its height. h is the room below, for spaceBetween.
func (s *surfaceDrawing) lay(r *renderer, img *image.RGBA, id string, x, y, w, h float64, depth int) float64 {
	c := s.comps[id]
	if c == nil || depth > 32 || !s.shown(id) {
		return 0
	}
	switch c["component"] {
	case "Column":
		kids := s.kids(c)
		spread := c["justify"] == "spaceBetween" && h > 0 && len(kids) > 1
		gap := surfaceGap
		if g, ok := c["gap"].(float64); ok && g >= 0 && g <= 64 {
			gap = g
		}
		top := y
		for i, k := range kids {
			if spread && i == len(kids)-1 {
				// The last child sits at the bottom, with its question above it.
				kh := s.lay(r, nil, k, x, 0, w, 0, depth+1) + s.askH(r, k, w)
				y = max(y, top+h-kh)
			}
			y += s.ask(r, img, k, x, y, w)
			y += s.lay(r, img, k, x, y, w, 0, depth+1)
			if i < len(kids)-1 {
				y += gap
			}
		}
		return y - top
	case "Row":
		kids := s.kids(c)
		if s.gone != "" && s.holdsAny(id) {
			if img != nil {
				r.fillRoundRect(img, x, y, x+w, y+buttonH, buttonH/2, r.tinted(r.pal.text, 0.07))
				tw := r.width(r.clean(s.gone, true), 13, true)
				r.text(img, s.gone, x+w/2-tw/2, y+buttonH/2+4.5, 13, true, r.pal.gray, 0)
			}
			return buttonH
		}
		widths := make([]float64, len(kids))
		total, rowH, flex := 0.0, 0.0, 0
		gaps := buttonGap * float64(len(kids)-1)
		for i, k := range kids {
			if fw, fixed := s.fixedWidth(r, k); fixed {
				widths[i] = fw
				total += fw
			} else {
				flex++
			}
		}
		if total+gaps > w {
			for i := range widths {
				widths[i] = (w - gaps) / float64(len(kids))
			}
		} else if flex > 0 {
			// Text in a row: an end-aligned one fits its words; the rest share what's left.
			left, share := w-total-gaps, 0
			for i, k := range kids {
				if widths[i] == 0 && s.comps[k]["align"] == "end" {
					widths[i] = min(left/2, s.textWidth(r, k)+2)
					left -= widths[i]
				} else if widths[i] == 0 {
					share++
				}
			}
			for i := range widths {
				if widths[i] == 0 && share > 0 {
					widths[i] = left / float64(share)
				}
			}
		}
		for i, k := range kids {
			rowH = max(rowH, s.lay(r, img, k, x, y, widths[i], 0, depth+1))
			x += widths[i] + buttonGap
		}
		return rowH
	case "Text":
		size, bold, rr := 12.5, false, r
		switch c["variant"] {
		case "title":
			size, bold = 18, true
		case "heading":
			size, bold = 14, true
		case "caption":
			size, bold = 11.5, true
		case "code":
			size, rr = codeSize, r.mono()
		}
		lines := rr.wrap(s.str(c, "text"), size, bold, w)
		lineH := size * 1.45
		if img != nil {
			for i, l := range lines {
				lx := x
				if c["align"] == "end" {
					lx = x + w - rr.width(rr.clean(l, bold), size, bold)
				}
				rr.text(img, l, lx, y+size+float64(i)*lineH, size, bold, toneColor(r, s.toneOf(c)), w)
			}
		}
		return float64(len(lines)) * lineH
	case "Notice":
		bright := !(c["flash"] == true && s.dim)
		return s.notice(r, img, s.str(c, "text"), s.toneOf(c), bright, x, y, w)
	case "Diff":
		return s.diff(r, img, s.get(c, "lines"), x, y, w)
	case "Dot":
		if img != nil {
			r.fillCircle(img, x+5, y+10, 4.5, toneColor(r, s.toneOf(c)))
		}
		return 20
	case "List":
		items, _ := s.get(c, "items").([]any)
		tpl, _ := c["template"].(string)
		if len(items) == 0 {
			empty, _ := c["empty"].(string)
			lines := r.wrap(empty, 12.5, false, w)
			if img != nil {
				for i, l := range lines {
					r.text(img, l, x, y+12.5+float64(i)*18, 12.5, false, r.pal.gray, w)
				}
			}
			return float64(len(lines)) * 18
		}
		saved, top := s.scope, y
		for i, it := range items {
			if i > 0 {
				y += surfaceGap + 4
			}
			s.scope = it
			y += s.lay(r, img, tpl, x, y, w, 0, depth+1)
		}
		s.scope = saved
		return y - top
	case "Divider":
		if img != nil {
			r.fillRect(img, x, y, x+w, y+1, r.pal.divider)
		}
		return 1
	case "Button":
		if c["variant"] == "plain" { // no chrome: its child, and the whole of it presses
			child, _ := c["child"].(string)
			h := s.lay(r, img, child, x, y, w, 0, depth+1)
			if img != nil {
				s.hits = append(s.hits, surfaceHit{s.actionOf(c), s.eventContext(c), x, y - 4, x + w, y + h + 4})
			}
			return h
		}
		if img != nil {
			s.button(r, img, c, x, y, w)
		}
		return buttonH
	}
	return 0
}

// fixedWidth is how wide a component is in a Row when it decides for itself:
// a button fits its label, a dot is a dot. Anything else shares the rest.
func (s *surfaceDrawing) fixedWidth(r *renderer, id string) (float64, bool) {
	c := s.comps[id]
	if c == nil {
		return 0, false
	}
	switch c["component"] {
	case "Dot":
		return 10, true
	case "Button":
		if c["variant"] == "plain" {
			return 0, false
		}
		return s.buttonWidth(r, c), true
	}
	return 0, false
}

func (s *surfaceDrawing) textWidth(r *renderer, id string) float64 {
	c := s.comps[id]
	size, bold := 12.5, false
	switch c["variant"] {
	case "heading":
		size, bold = 14, true
	case "caption":
		size, bold = 11.5, true
	}
	return r.width(r.clean(s.str(c, "text"), bold), size, bold)
}

func (s *surfaceDrawing) buttonWidth(r *renderer, c map[string]any) float64 {
	label, key := s.buttonLabel(c)
	extra := 40.0
	if key != "" {
		extra += 22
	}
	return r.width(r.clean(label, true), 13, true) + extra
}

func (s *surfaceDrawing) buttonLabel(c map[string]any) (label, key string) {
	if child, ok := c["child"].(string); ok && s.comps[child] != nil {
		label = s.str(s.comps[child], "text")
	}
	key, _ = c["key"].(string)
	if name := s.actionOf(c); name != "" && name == s.confirming {
		if cf := s.actions[name].Confirm; cf != nil {
			label, key = cf.Label, cf.Key
		}
	}
	return label, key
}

func (s *surfaceDrawing) button(r *renderer, img *image.RGBA, c map[string]any, x, y, w float64) {
	fade := 1.0
	if s.asleep[s.actionOf(c)] {
		fade = 0.45
	}
	s.hits = append(s.hits, surfaceHit{s.actionOf(c), s.eventContext(c), x, y, x + w, y + buttonH})
	label, key := s.buttonLabel(c)
	t := tone(c)
	bg, fg := r.tinted(r.pal.text, 0.09*fade), premulOr(r, toneColor(r, t), fade)
	if c["variant"] == "primary" {
		fill := r.pal.accent
		if t != "" && t != "neutral" && t != "muted" {
			fill = toneColor(r, t)
		}
		bg, fg = r.tinted(fill, fade), rgb(255, 255, 255)
	}
	r.fillRoundRect(img, x, y, x+w, y+buttonH, buttonH/2, bg)
	lw := r.width(r.clean(label, true), 13, true)
	capW := 0.0
	if key != "" {
		capW = 16 + 6
	}
	cx := x + w/2 - (lw+capW)/2
	r.drawRaw(img, r.clean(label, true), cx, y+buttonH/2+4.5, 13, true, fg)
	if key != "" {
		kx := cx + lw + 6
		r.fillRoundRect(img, kx, y+7, kx+16, y+buttonH-7, 4, premul(rgb(255, 255, 255), 0.16*fade))
		m := r.mono()
		kw := m.width(key, 10.5, true)
		m.drawRaw(img, key, kx+8-kw/2, y+buttonH/2+3.8, 10.5, true, fg)
	}
}

func (s *surfaceDrawing) notice(r *renderer, img *image.RGBA, words, t string, bright bool, x, y, w float64) float64 {
	lines := r.wrap(words, 13.5, true, w-32)
	bh := float64(len(lines))*20 + 18
	if img != nil {
		a := 0.16
		if bright {
			a = 0.42
		}
		col := toneColor(r, t)
		r.fillRoundRect(img, x, y, x+w, y+bh, 8, r.tinted(col, a))
		r.fillRect(img, x, y+4, x+4, y+bh-4, col)
		for i, l := range lines {
			r.text(img, l, x+16, y+23+float64(i)*20, 13.5, true, r.pal.text, w-32)
		}
	}
	return bh
}

// ask draws the "are you sure?" above a child that holds the confirming
// action's button, and returns its height with the gap.
func (s *surfaceDrawing) ask(r *renderer, img *image.RGBA, id string, x, y, w float64) float64 {
	h := s.askH(r, id, w)
	if h > 0 && img != nil {
		s.notice(r, img, s.actions[s.confirming].Confirm.Ask, s.askTone(), true, x, y, w)
	}
	return h
}

// askTone is the question's tone: the button's own when it warns (a red
// Destroy asks in red), amber otherwise.
func (s *surfaceDrawing) askTone() string {
	for _, c := range s.comps {
		if c["component"] == "Button" && s.actionOf(c) == s.confirming && tone(c) == "error" {
			return "error"
		}
	}
	return "warning"
}

func (s *surfaceDrawing) askH(r *renderer, id string, w float64) float64 {
	if s.confirming == "" || s.actions[s.confirming].Confirm == nil || !s.holds(id, s.confirming, 0) {
		return 0
	}
	return s.notice(r, nil, s.actions[s.confirming].Confirm.Ask, "error", true, 0, 0, w) + surfaceGap
}

func (s *surfaceDrawing) holds(id, action string, depth int) bool {
	c := s.comps[id]
	if c == nil || depth > 32 {
		return false
	}
	if c["component"] == "Button" {
		return s.actionOf(c) == action
	}
	if c["component"] == "Column" {
		return false // a column asks for its own children
	}
	for _, k := range children(c) {
		if s.holds(k, action, depth+1) {
			return true
		}
	}
	return false
}

// holdsAny is whether a Row holds any button with an action.
func (s *surfaceDrawing) holdsAny(id string) bool {
	for name := range s.actions {
		if s.holds(id, name, 0) {
			return true
		}
	}
	return false
}

func (s *surfaceDrawing) diff(r *renderer, img *image.RGBA, v any, x, y, w float64) float64 {
	items, _ := v.([]any)
	var lines []codeLine
	for _, it := range items {
		m, _ := it.(map[string]any)
		op, _ := m["op"].(string)
		text, _ := m["text"].(string)
		kind := lnPlain
		switch op {
		case "+":
			kind = lnAdd
		case "-":
			kind = lnDel
		case "…":
			kind = lnNote
		}
		lines = append(lines, codeLine{kind, text})
	}
	m := r.mono()
	cols := max(10, int((w-2*codePad-14)/m.width("M", codeSize, false)))
	lines = wrapCode(lines, cols)
	boxH := float64(len(lines))*codeLineH + 2*codePad
	if img == nil {
		return boxH
	}
	r.fillRoundRect(img, x, y, x+w, y+boxH, 8, r.tinted(r.pal.text, 0.06))
	ly := y + codePad
	for _, l := range lines {
		ink, mark := r.pal.gray, ""
		switch l.kind {
		case lnAdd:
			r.fillRect(img, x, ly, x+w, ly+codeLineH, r.tinted(r.green(), 0.14))
			ink, mark = r.green(), "+"
		case lnDel:
			r.fillRect(img, x, ly, x+w, ly+codeLineH, r.tinted(r.red(), 0.14))
			ink, mark = r.red(), "−"
		case lnNote:
			ink = r.pal.faint
		}
		base := ly + codeLineH - 4.5
		if mark != "" {
			m.drawRaw(img, mark, x+codePad, base, codeSize, true, ink)
		}
		m.drawRaw(img, codeText(m, l.text), x+codePad+14, base, codeSize, false, ink)
		ly += codeLineH
	}
	return boxH
}

// naturalH is the height the surface needs at width w, padding included.
func (s *surfaceDrawing) naturalH(r *renderer, w float64) float64 {
	return s.lay(r, nil, "root", sheetPad, sheetPad, w-2*sheetPad, 0, 0) + 2*sheetPad
}

// draw lays the whole surface into the image.
func (s *surfaceDrawing) draw(r *renderer, img *image.RGBA, w, h float64) {
	s.drawAt(r, img, w, h, 0)
}

// drawAt draws it moved down by dy (up, when scrolled). A surface that pins
// its last child to the bottom fills the height; any other is as tall as it is.
func (s *surfaceDrawing) drawAt(r *renderer, img *image.RGBA, w, h, dy float64) {
	s.hits = s.hits[:0]
	if dy != 0 {
		s.lay(r, img, "root", sheetPad, sheetPad+dy, w-2*sheetPad, 0, 0)
		return
	}
	s.lay(r, img, "root", sheetPad, sheetPad, w-2*sheetPad, h-2*sheetPad, 0)
}
