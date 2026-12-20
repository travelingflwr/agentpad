package main

// Sending a card's suggestion from the board. A press doesn't send at once:
// it waits 1.5 s, and Esc in that time takes it back. When the time is up
// the agent is checked again, and the suggestion goes only if the agent is
// still idle on the same turn, so it can never land in a prompt Claude Code
// is showing, or answer a turn you've moved on from.

import (
	"errors"
	"fmt"
	"time"
)

const sendDelay = 1500 * time.Millisecond

// queuedSend is a suggestion on its way, until it's sent or taken back.
type queuedSend struct {
	Session string
	Project string
	Text    string
	Index   int       // which of the card's suggestions
	Turn    time.Time // the card's turn: the send goes only if it's still current
	At      time.Time // when it goes
}

// queueSuggestion checks that suggestion i of the session's card can be
// sent, and returns it queued.
func queueSuggestion(session string, i int, now time.Time) (queuedSend, error) {
	a, ok := loadAgent(session)
	if !ok {
		return queuedSend{}, errors.New("That agent has gone")
	}
	c, ok := loadCard(session)
	if !ok || i < 0 || i >= len(c.Suggestions) {
		return queuedSend{}, errors.New("No suggestion to send")
	}
	if err := canSend(a); err != nil {
		return queuedSend{}, err
	}
	s := c.Suggestions[i]
	text := s.Text
	if s.Command != "" {
		text = s.Command
	}
	return queuedSend{Session: session, Project: a.Project(), Text: text, Index: i, Turn: c.Turn, At: now.Add(sendDelay)}, nil
}

func canSend(a Agent) error {
	switch {
	case a.State == stWorking:
		return errors.New("It's working: wait until it's done")
	case a.State == stWaiting:
		return errors.New("It's asking you something first")
	case a.State != stIdle && !(a.Owned && a.State == stEnded):
		return errors.New("That session has ended")
	case !a.Owned && (a.RexSession == "" || a.RexBlock == ""):
		return errors.New("That session isn't in Rex")
	}
	return nil
}

func (q queuedSend) due(now time.Time) bool { return !now.Before(q.At) }

// sending is what the board says while the send waits.
func (q queuedSend) sending() string {
	return fmt.Sprintf("Sending to %s · Esc undoes", q.Project)
}

// typeIntoPane is how a send reaches the agent. A variable, so tests can
// stand in for Rex.
var typeIntoPane = sendPrompt

// send checks the agent once more and types the suggestion into its pane.
func (q queuedSend) send() error {
	a, ok := loadAgent(q.Session)
	if !ok {
		return errors.New("That agent has gone")
	}
	if c, ok := loadCard(q.Session); !ok || !c.Turn.Equal(q.Turn) {
		return errors.New("Not sent: it has moved on")
	}
	if err := canSend(a); err != nil {
		return fmt.Errorf("Not sent: %s", lowerFirst(err.Error()))
	}
	if a.Owned {
		// Only the bridge can reach the engine that runs it.
		if err := sendOwnedSuggestion(q.Session, q.Index, q.Turn); err != nil {
			return fmt.Errorf("Not sent: %v", err)
		}
		return nil
	}
	if err := typeIntoPane(a.RexSession, a.RexBlock, q.Text); err != nil {
		return fmt.Errorf("Not sent: %v", err)
	}
	return nil
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return string(s[0]|0x20) + s[1:]
}

// leadPoint is the card's point the board shows when it has room for one:
// a failure first, then a decision, a step for you, a caveat, then the
// first point.
func leadPoint(c Card) CardPoint {
	rank := map[string]int{"error": 0, "question": 1, "action": 2, "warning": 3, "waiting": 4}
	best, bestRank := c.Points[0], 9
	for _, p := range c.Points {
		if r, ok := rank[p.Kind]; ok && r < bestRank {
			best, bestRank = p, r
		}
	}
	return best
}
