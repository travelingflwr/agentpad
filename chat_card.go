package main

// The turn card in the chat: its points under the turn's last reply, and
// its suggestions as chips above the composer. A chip, or Tab in an empty
// box, puts the suggestion in the composer, where you can change it before
// Enter sends it. A card made without a model (you were watching) only
// repeats the reply, so the chat shows only cards a model wrote.

import (
	"image"
	"image/color"
	"strings"
)

const (
	cardPad     = 10.0
	cardTextSz  = 12.5
	cardLineH   = 18.0
	chipRowH    = 30.0
	chipTextSz  = 12.0
	chipMaxText = 220.0
)

// chatCard is the card the chat shows for an agent: a model's card for its
// finished turn, or nil.
func chatCard(a Agent, have bool) *Card {
	if !have || a.State != stIdle || a.Card == nil || a.Card.By == "local" || len(a.Card.Points) == 0 {
		return nil
	}
	return a.Card
}

// cardMarkdown is a point's text with its key words in bold.
func cardMarkdown(p CardPoint) string {
	md := strings.NewReplacer("*", "", "`", "").Replace(p.Text)
	for _, k := range p.Key {
		if k = strings.NewReplacer("*", "", "`", "").Replace(k); k != "" {
			md = strings.Replace(md, k, "**"+k+"**", 1)
		}
	}
	return md
}

func kindColor(r *renderer, kind string) color.RGBA {
	switch kind {
	case "done":
		return r.green()
	case "error":
		return r.red()
	case "question", "action", "warning":
		return r.amber()
	case "waiting":
		return r.pal.accent
	}
	return r.pal.gray
}

// drawCard draws the card's points with its top at y (or only measures,
// when the painter has no image) and returns its height.
func (ch *chatView) drawCard(p painter, c *Card, x0, x1, y float64) float64 {
	r := p.r
	textX := x0 + cardPad + 16
	maxW := x1 - textX - cardPad
	h := cardPad - 2
	for _, pt := range c.Points {
		h += float64(len(wrapRich(r, cardMarkdown(pt), cardTextSz, maxW))) * cardLineH
	}
	h += cardPad
	if p.img == nil {
		return h
	}
	p.roundRect(x0, y, x1, y+h, 10, r.tinted(r.pal.text, 0.05))
	ly := y + cardPad - 2
	for _, pt := range c.Points {
		p.circle(x0+cardPad+5, ly+cardLineH/2+1, 3.5, kindColor(r, pt.Kind))
		col := r.pal.text
		if pt.Kind == "info" || pt.Kind == "done" {
			col = mix(r.pal.text, r.pal.gray, 0.35)
		}
		ly = ch.richText(p, cardMarkdown(pt), textX, ly, maxW, cardTextSz, cardLineH, col)
	}
	return h
}

// cardKey changes when the card does, for the drawings' cache keys.
func (ch *chatView) cardKey() string { return cardMade(ch.card) }

func cardMade(c *Card) string {
	if c == nil {
		return ""
	}
	return c.Made.String()
}

// suggestionText is what a suggestion puts in the composer.
func suggestionText(s CardSuggestion) string {
	if s.Command != "" {
		return s.Command
	}
	return s.Text
}

// showChips reports whether the suggestions show above the composer: a
// card with some, nothing else up there, and the box empty or holding one
// of them.
func (ch *chatView) showChips() bool {
	c := ch.card
	if c == nil || len(c.Suggestions) == 0 || ch.ask != nil || ch.busy || len(ch.menuItems()) > 0 {
		return false
	}
	return ch.in.empty() || ch.chipIndex() >= 0
}

// chipIndex is which suggestion the box holds, or -1.
func (ch *chatView) chipIndex() int {
	if ch.card == nil {
		return -1
	}
	in := ch.in.String()
	for i, s := range ch.card.Suggestions {
		if in == suggestionText(s) {
			return i
		}
	}
	return -1
}

// nextChip is the suggestion Tab puts in the box: the first, then the next.
func (ch *chatView) nextChip() (string, bool) {
	if !ch.showChips() {
		return "", false
	}
	i := (ch.chipIndex() + 1) % len(ch.card.Suggestions)
	return suggestionText(ch.card.Suggestions[i]), true
}

// drawChips draws the suggestions in a row at y and records them as
// buttons ("chip:N").
func (ch *chatView) drawChips(r *renderer, img *image.RGBA, x0, x1, y float64) {
	held := ch.chipIndex()
	x := x0
	for i, s := range ch.card.Suggestions {
		label := suggestionText(s)
		lw := r.width(r.fit(r.clean(label, false), chipTextSz, false, chipMaxText), chipTextSz, false)
		bw := lw + 24
		if i == 0 && held < 0 {
			bw += r.width("Tab", 10, true) + 10
		}
		if x+bw > x1 {
			break
		}
		bg, fg := r.tinted(r.pal.text, 0.08), r.pal.text
		if i == held {
			bg, fg = r.tinted(r.pal.accent, 0.22), r.pal.text
		}
		r.fillRoundRect(img, x, y+3, x+bw, y+chipRowH-3, (chipRowH-6)/2, bg)
		tx := x + 12
		r.text(img, label, tx, y+chipRowH/2+4.5, chipTextSz, false, fg, chipMaxText)
		if i == 0 && held < 0 {
			kx := tx + lw + 8
			m := r.mono()
			m.drawRaw(img, "Tab", kx, y+chipRowH/2+4, 10, true, r.pal.faint)
		}
		ch.buttons = append(ch.buttons, chatButton{"chip:" + string(rune('0'+i)), x, y + 3, x + bw, y + chipRowH - 3})
		x += bw + 8
	}
}

// cardMessage is the card as an item of the surface chat's log: its points
// a line each, toned by the point the board would lead with.
func cardMessage(c *Card) map[string]any {
	lines := make([]string, len(c.Points))
	pts := make([]map[string]string, len(c.Points))
	for i, p := range c.Points {
		lines[i] = "• " + p.Text
		pts[i] = map[string]string{"kind": p.Kind, "text": p.Text}
	}
	tone := "success"
	switch leadPoint(*c).Kind {
	case "error":
		tone = "error"
	case "question", "action", "warning":
		tone = "warning"
	case "info", "waiting":
		tone = "neutral"
	}
	return map[string]any{"user": false, "claude": false, "tool": false, "note": false,
		"card": true, "tone": tone, "text": strings.Join(lines, "\n"), "points": pts}
}

// surfaceSuggestions is the card's suggestions as the surface's buttons.
func surfaceSuggestions(c *Card) []map[string]any {
	if c == nil {
		return []map[string]any{}
	}
	out := make([]map[string]any, len(c.Suggestions))
	for i, s := range c.Suggestions {
		out[i] = map[string]any{"index": i, "text": suggestionText(s)}
	}
	return out
}
