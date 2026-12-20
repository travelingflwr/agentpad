package main

// engine-probe drives one owned session through agentpad-engine, the Agent
// SDK helper in engine/, and times each step. It's roadmap step 1b: the
// evidence for moving chat onto an owned engine, not a feature.
//
//	agentpad engine-probe [-engine PATH] DIR

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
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
	Message   string          `json:"message"`
	Questions json.RawMessage `json:"questions"`
}

// sdkEngine is one running agentpad-engine.
type sdkEngine struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	events chan engineEvent
	start  time.Time
}

func startSDKEngine(bin string) (*sdkEngine, error) {
	cmd := exec.Command(bin)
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

// rss is the resident memory of pid and its children, in MB.
func rss(pid int) float64 {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,rss=").Output()
	if err != nil {
		return 0
	}
	kids := map[int][]int{}
	mem := map[int]int{}
	for _, l := range strings.Split(string(out), "\n") {
		var p, pp, r int
		if n, _ := fmt.Sscan(l, &p, &pp, &r); n == 3 {
			kids[pp] = append(kids[pp], p)
			mem[p] = r
		}
	}
	total := 0
	var walk func(int)
	walk = func(p int) {
		total += mem[p]
		for _, k := range kids[p] {
			walk(k)
		}
	}
	walk(pid)
	return float64(total) / 1024
}

func runEngineProbe(args []string) error {
	fs := flag.NewFlagSet("engine-probe", flag.ContinueOnError)
	bin := fs.String("engine", "engine/dist/agentpad-engine", "the agentpad-engine binary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := fs.Arg(0)
	if dir == "" {
		return errors.New("usage: agentpad engine-probe [-engine PATH] DIR")
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		return errors.New("claude isn't on PATH")
	}
	step := func(name string, t time.Time, note string) {
		fmt.Printf("%-28s %7.2fs  %s\n", name, time.Since(t).Seconds(), note)
	}

	// 1. Start, and send one message.
	e, err := startSDKEngine(*bin)
	if err != nil {
		return err
	}
	if _, err := e.until("ready", 10*time.Second, nil); err != nil {
		return err
	}
	step("helper ready", e.start, "")
	if err := e.send(map[string]any{"type": "start", "cwd": dir, "claude": claude}); err != nil {
		return err
	}
	t := time.Now()
	if err := e.send(map[string]any{"type": "send", "text": "Reply with only the word pong."}); err != nil {
		return err
	}
	var session string
	var firstText time.Duration
	sess, err := e.until("session", 60*time.Second, nil)
	if err != nil {
		return err
	}
	session = sess.ID
	step("session started", t, session)
	res, err := e.until("result", 120*time.Second, func(ev engineEvent) {
		if ev.Type == "text" && firstText == 0 {
			firstText = time.Since(t)
		}
	})
	if err != nil {
		return err
	}
	step("first reply done", t, fmt.Sprintf("first text at %.2fs, ok=%v", firstText.Seconds(), res.OK))
	fmt.Printf("%-28s %7.0f MB\n", "memory, idle", rss(e.cmd.Process.Pid))

	// 2. A tool call that needs approval.
	t = time.Now()
	// Your own permission rules still apply, so ask for something they're
	// unlikely to allow already: a new file.
	e.send(map[string]any{"type": "send", "text": "Create a file named probe.txt containing the word hello, using the Write tool. Then say done."})
	var toolOut string
	seeTool := func(ev engineEvent) {
		if ev.Type == "tool_result" {
			toolOut = strings.TrimSpace(ev.Text)
		}
	}
	perm, err := e.until("permission|result", 120*time.Second, seeTool)
	if err != nil {
		return err
	}
	if perm.Type == "permission" {
		step("permission asked", t, perm.Tool)
		e.send(map[string]any{"type": "decide", "id": perm.ID, "allow": true})
		if _, err = e.until("result", 120*time.Second, seeTool); err != nil {
			return err
		}
		step("tool approved and run", t, fmt.Sprintf("result %q", toolOut))
	} else {
		step("tool ran, no ask", t, "your permission rules allowed it")
	}

	// 3. A multiple-choice question.
	t = time.Now()
	e.send(map[string]any{"type": "send", "text": "Use the AskUserQuestion tool to ask me which color I prefer, red or blue. Then reply with only the color I chose."})
	qe, err := e.until("question", 120*time.Second, nil)
	if err != nil {
		return err
	}
	var qs []struct {
		Question string `json:"question"`
	}
	json.Unmarshal(qe.Questions, &qs)
	if len(qs) == 0 {
		return errors.New("a question with no questions")
	}
	step("question asked", t, qs[0].Question)
	e.send(map[string]any{"type": "answer", "id": qe.ID, "answers": map[string]string{qs[0].Question: "Blue"}})
	var said string
	res, err = e.until("result", 120*time.Second, func(ev engineEvent) {
		if ev.Type == "assistant" {
			said = ev.Text
		}
	})
	if err != nil {
		return err
	}
	step("answered", t, fmt.Sprintf("reply %q", strings.TrimSpace(said)))

	// 4. Interrupt a long reply.
	e.send(map[string]any{"type": "send", "text": "Write the numbers from 1 to 400, one per line, with no other text."})
	if _, err := e.until("text", 120*time.Second, nil); err != nil {
		return err
	}
	time.Sleep(time.Second)
	t = time.Now()
	e.send(map[string]any{"type": "interrupt"})
	res, err = e.until("result", 60*time.Second, nil)
	if err != nil {
		return err
	}
	step("interrupted", t, fmt.Sprintf("ok=%v", res.OK))
	fmt.Printf("%-28s %7.0f MB\n", "memory, after four turns", rss(e.cmd.Process.Pid))

	// 5. Restart the helper and resume the same session.
	e.stop()
	t = time.Now()
	e, err = startSDKEngine(*bin)
	if err != nil {
		return err
	}
	e.until("ready", 10*time.Second, nil)
	e.send(map[string]any{"type": "start", "cwd": dir, "claude": claude, "resume": session})
	e.send(map[string]any{"type": "send", "text": "In one line: what command did you run earlier, and which color did I pick?"})
	said = ""
	res, err = e.until("result", 120*time.Second, func(ev engineEvent) {
		if ev.Type == "assistant" {
			said = ev.Text
		}
	})
	if err != nil {
		return err
	}
	step("restarted and resumed", t, fmt.Sprintf("same session %v, reply %q", res.Session == session, strings.TrimSpace(said)))
	e.stop()
	return nil
}
