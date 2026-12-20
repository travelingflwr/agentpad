package main

// The client side of agentpad-engine (engine/), the Agent SDK helper that
// runs an owned session: start it, send it commands, read its events.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

type engineEvent struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Text      string          `json:"text"`
	Delta     string          `json:"delta"`
	Name      string          `json:"name"`
	Tool      string          `json:"tool"`
	OK        bool            `json:"ok"`
	Error     bool            `json:"error"`
	Session   string          `json:"session"`
	Cwd       string          `json:"cwd"`
	Message   string          `json:"message"`
	Questions json.RawMessage `json:"questions"`
	// A permission request's tool input and Claude Code's suggestions for
	// "always allow".
	Input       json.RawMessage `json:"input"`
	Suggestions json.RawMessage `json:"suggestions"`
}

// sdkEngine is one running agentpad-engine.
type sdkEngine struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	events chan engineEvent
	start  time.Time
}

func startSDKEngine(bin string, env ...string) (*sdkEngine, error) {
	cmd := exec.Command(bin)
	if len(env) > 0 {
		cmd.Env = env
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	e := &sdkEngine{cmd: cmd, in: in, events: make(chan engineEvent, 256), start: time.Now()}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			var ev engineEvent
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				e.events <- ev
			}
		}
		close(e.events)
	}()
	return e, nil
}

func (e *sdkEngine) send(cmd map[string]any) error {
	b, _ := json.Marshal(cmd)
	_, err := e.in.Write(append(b, '\n'))
	return err
}

// until reads events until one of the given types ("a|b") arrives, handing each one
// to see on the way. It gives up after limit.
func (e *sdkEngine) until(kind string, limit time.Duration, see func(engineEvent)) (engineEvent, error) {
	deadline := time.After(limit)
	for {
		select {
		case ev, ok := <-e.events:
			if !ok {
				return engineEvent{}, errors.New("engine exited")
			}
			if see != nil {
				see(ev)
			}
			if ev.Type == "error" {
				return ev, errors.New(ev.Message)
			}
			for _, k := range strings.Split(kind, "|") {
				if ev.Type == k {
					return ev, nil
				}
			}
		case <-deadline:
			return engineEvent{}, fmt.Errorf("no %s after %s", kind, limit)
		}
	}
}

// stop asks the helper to end, and kills it if it hasn't within a few seconds.
func (e *sdkEngine) stop() {
	e.send(map[string]any{"type": "stop"})
	done := make(chan struct{})
	go func() { e.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		e.cmd.Process.Kill()
		<-done
	}
}
